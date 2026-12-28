import ast
import datetime
import io
import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch, Mock

import operations as ops


class OperationsTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.op = dict(
            Action="sql",
            Alias="main",
            Project="api",
            SQL="SELECT 1",
            Transaction=False,
            DB=dict(
                Service="db",
                Engine="postgres",
                Backup=dict(
                    Enabled=True,
                    Before=dict(Deploy=False, Migration=True),
                    Retention=dict(Daily=2, Weekly=0, Monthly=0),
                ),
            ),
        )
        self.trust = patch.object(ops, "trusted")
        self.trust.start()
        self.addCleanup(self.trust.stop)

    def test_embedded_helpers_do_not_shadow_existing_functions(self):
        def names(file):
            tree = ast.parse(Path(__file__).with_name(file).read_text())
            return {n.name for n in tree.body if isinstance(n, (ast.FunctionDef, ast.ClassDef))}

        existing = names("host.py") | names("deploy.py")
        self.assertFalse(existing & names("operations.py"))
        self.assertFalse((existing | names("operations.py")) & names("snapshot.py"))

    def test_sql(self):
        self.assertTrue(ops.sql_plan(self.op)[0])
        for sql in ("SELECT 1;DROP TABLE users", "TRUNCATE t", "DELETE FROM app", "UPDATE test SET x=0"):
            self.assertFalse(ops.sql_plan(dict(self.op, SQL=sql))[0])
        self.assertIn("no WHERE", ops.sql_plan(dict(self.op, SQL="delete from app"))[1])
        for sql in ("\\i private", "system echo", "BEGIN; SELECT 1; COMMIT;"):
            with self.assertRaises(ops.Failure):
                ops.sql_plan(dict(self.op, SQL=sql, Transaction=True))

    def test_archive_ownership_and_integrity(self):
        db = ops.Database(self.root, self.op, None)
        key = "2026-01-01_12-00-00_000001+0330-abcdef12"
        folder = db.store / key
        folder.mkdir(parents=True)
        dump = folder / "database.dump"
        dump.write_bytes(b"fixture")
        (folder / "metadata.json").write_text(
            json.dumps(dict(ID=key, Filename=dump.name, Checksum=ops.checksum(dump)))
        )
        self.assertEqual(db.stored(key)[0], dump)
        dump.write_bytes(b"corrupt")
        for value in (key, "../../escape", "bad"):
            with self.assertRaises(ops.Failure):
                db.stored(value)
        dump.unlink()
        dump.symlink_to(folder / "metadata.json")
        with self.assertRaises(ops.Failure):
            db.stored(key, False)

    def test_download_size(self):
        with patch.object(ops, "emit") as emit:
            ops.backup_stream(io.BytesIO(b"payload"), None, 7)
            emit.assert_called_once_with(Data="cGF5bG9hZA==", TransferTotal=7)

    def test_transfer_checks_length(self):
        src = io.BytesIO(b"0123456789")
        dest = io.BytesIO()
        ops.backup_stream(src, dest, 6)
        self.assertEqual(dest.getvalue(), b"012345")
        with self.assertRaises(ops.Failure):
            ops.backup_stream(src, dest, 5)

    def test_retention_ignores_emergency_and_manual(self):
        db = ops.Database(self.root, self.op, None)
        items = [
            dict(ID=str(n), Reason=reason, Created=datetime.date(2026, 1, n).isoformat())
            for n, reason in enumerate(("manual", "pre-restore", "scheduled", "scheduled", "scheduled"), 1)
        ]
        with (
            patch.object(db, "history", return_value=items),
            patch.object(db, "stored"),
            patch.object(ops.shutil, "rmtree") as rm,
        ):
            db.prune()
            rm.assert_called_once_with(db.store / "3")

    def test_native_migration_backup(self):
        request = dict(MigrationID="new", Databases=dict(main=self.op["DB"]))
        with (
            patch.object(ops, "compose_args"),
            patch.object(ops, "inventory_services", return_value={"db": {}}),
            patch.object(ops, "Database") as db,
            patch.object(ops, "migration_ledger", return_value={}),
        ):
            with self.assertRaises(ops.Failure):
                ops.deployment_backups(self.root, request, {})
            ops.deployment_backups(self.root, request, dict(MigrationID="new"))
            db.assert_not_called()
            self.assertTrue(ops.deployment_backups(self.root, request, dict(MigrationID="old")))
            db.return_value.backup.assert_called_once_with("pre-migration", dict(MigrationID="old"))

    def test_failed_emergency_backup_never_restores(self):
        db = Mock(engine="postgres", service="db", name="main")
        db.backup.side_effect = ops.Failure("cannot dump")
        with patch.object(ops, "docker") as docker, self.assertRaises(ops.Failure):
            ops.apply_restore(
                db, self.root, {}, dict(New=""), {"app": {"State": {"Running": True}}}, [], None
            )
        db.restore.assert_not_called()
        self.assertEqual([x.args[0] for x in docker.call_args_list], ["stop", "start"])

    def test_cannot_seed_production_by_default(self):
        op = dict(self.op, Action="seed", Seed="demo")
        op["DB"].update(Environment="production", Seeds=dict(Allow=False))
        req = dict(Ops=op, Root=str(self.root), Dry=True)
        row = dict(Id="abc", State=dict(Status="running", StartedAt="now", Running=True))
        with (
            patch.object(ops, "read", return_value=""),
            patch.object(ops, "compose_args"),
            patch.object(ops, "inventory_services", return_value={"db": row}),
            patch.object(ops, "Database") as db,
        ):
            db.return_value.store = self.root
            db.return_value.name = "fixture"
            with self.assertRaisesRegex(ops.Failure, "Production seeds disabled"):
                ops.operations(req, None)
            db.return_value.sql.assert_not_called()

    def test_reset_failure_boundaries(self):
        op = dict(self.op, Action="reset", ResetSQL="TRUNCATE t", Seed="")
        op["DB"].update(Environment="test", Reset=dict(Script="reset.sql", Stop=["app", "off"], Redis=["cache"]))
        db = Mock(engine="postgres", service="db", store=self.root, root=self.root)
        services = {n: dict(State=dict(Running=n != "off")) for n in ("app", "off", "cache")}

        def apply():
            ops.maintenance(db, op, services, [], {}, False, None, "api/main", [])

        with (
            patch.object(ops, "docker") as docker,
            patch.object(ops, "maintenance_redis") as redis,
            patch.object(ops, "inventory_services", return_value=services),
        ):
            db.backup.side_effect = ops.Failure("cannot dump")
            with self.assertRaisesRegex(ops.Failure, "cannot dump"):
                apply()
            db.sql.assert_not_called()
            self.assertEqual([x.args for x in docker.call_args_list], [("stop", "app"), ("start", "app")])
            docker.reset_mock()
            db.backup.side_effect = None
            db.backup.return_value = dict(ID="verified")
            redis.side_effect = [None, ops.Failure("redis down")]
            with self.assertRaisesRegex(ops.Failure, "verified.*Redis"):
                apply()
            db.sql.assert_called_once()
            docker.assert_called_once_with("stop", "app", timeout=180)

    def test_managed_guards(self):
        db = Mock(engine="postgres", service="db", store=self.root, env={"USER": "x';RESET ROLE"})
        with self.assertRaises(ops.Failure):
            ops.maintenance_parameters(db, {"app.actor": "USER"})
        for action in ("seed", "seed-refresh", "seed-clear", "reset"):
            op = dict(self.op, Action=action, Seed="demo")
            op["DB"].update(Environment="production", Seeds=dict(Allow=False))
            with self.assertRaisesRegex(ops.Failure, "Production seeds disabled"):
                ops.maintenance(db, op, {}, [], {}, True, None, "api/main", [])
        db.backup.assert_not_called()
        db.sql.assert_not_called()

    def test_schedule_preview_and_unit(self):
        op = dict(self.op, Action="schedule-enable", SQL="")
        op["DB"]["Backup"].update(Schedule="0 3 * * *", Timezone="Asia/Tehran")
        with (
            patch.object(ops, "helper", b"pass\nserve()\n", create=True),
            patch.object(ops, "write") as writer,
            patch.object(ops, "run_db") as run,
        ):
            ops.schedule(self.root, op, dict(Dry=True), "rev")
            writer.assert_not_called()
            run.assert_not_called()
            ops.schedule(self.root, op, dict(Dry=False), "rev")
            self.assertIn("03:00:00 Asia/Tehran", writer.call_args_list[-1].args[1])
            compile(writer.call_args_list[0].args[1], "script", "exec")
            self.assertIn("scheduled", writer.call_args_list[0].args[1])
