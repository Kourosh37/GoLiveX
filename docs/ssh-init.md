# First SSH login

Run `glx init` in an interactive terminal. Enter the workspace name, SSH host (IP address or hostname), username and port. Use **Existing SSH key or agent** for an existing identity. Leave the key field blank for the default keys or agent. This path remains offline and only writes the configuration.

For a new server, choose **First login with password**. The Linux account must already exist, allow password and public-key authentication and have Python 3 available. Enter the domain and project paths. Review the target and key location before confirming. If required GLX offers to install the local OpenSSH tools separately.

1. GLX creates a dedicated Ed25519 pair under `~/.ssh/glx-<id>/`. The ID depends on the SSH host, port and username. The generated private key has no passphrase. Keep your local account and disk protected. For encrypted keys use an existing key and agent.
2. On first contact compare the fingerprint displayed by [OpenSSH](https://man.openbsd.org/ssh_config#StrictHostKeyChecking) with the server console or a trusted provider record. Cancel on any mismatch. An accepted fingerprint is saved in known_hosts. Changed host keys are refused.
3. Enter the account password in the OpenSSH terminal prompt. GLX gives OpenSSH one password attempt. It never requests the password as an argument, variable or YAML field. The remote helper receives only the public key on stdin. It appends to the account's ~/.ssh/authorized_keys without sudo and preserves existing lines and key restrictions.
4. GLX opens a new noninteractive connection using only the dedicated identity. After successful verification it saves the identity path in the workspace. Run `glx doctor --remote` to check deployment prerequisites. Non-root deployment requires noninteractive sudo.

On interruption or verification failure the local key pair and any completed remote insertion remain available. Run init with the same account again to reuse the pair. GLX tries key authentication before requesting another password. Inspect mismatched key files manually. A failed config write leaves any existing workspace intact. To revoke access, remove the corresponding public key from the server with an independent admin session. This workflow leaves server login policy unchanged. Review [SSH hardening](security.md) separately.
