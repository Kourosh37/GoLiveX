package buildinput

import "testing"

func TestGeneratedFilters(t *testing.T) {
	for runtime, artifact := range map[string]string{
		"go": "cmd/backend.test", "node": "build/assets/index.js", "deno": ".deno/x", "rust": "target/release/app",
		"python": "pkg.egg-info/a", "dotnet": "Api/obj/project.assets.json", "java": "build/libs/app.jar", "ruby": "vendor/bundle/cache/gem",
		"php": "vendor/autoload.php", "static": "images/.DS_Store",
	} {
		t.Run(runtime, func(t *testing.T) {
			rules := Ignore(runtime, true)
			skip := Filter(rules)
			for _, file := range []string{artifact, "site/node_modules/lib/index.js", "web/.next/cache/file", "a/.env.production", "a/.cache/file", "tmp/x.log", "src/__pycache__/x.pyc"} {
				if !skip(file) {
					t.Error(file)
				}
			}
			for _, file := range []string{"Dockerfile", "glx-deploy.yaml", "compose.yaml", "app/source.tsx", "public/images/logo.png", "go.sum", "package-lock.json", "src/target.go", "vendor.go", "public/build/app.js", "src/bin/example.rs", "bin/rails"} {
				if !(runtime == "dotnet" && (file == "src/bin/example.rs" || file == "bin/rails")) && skip(file) {
					t.Error(file)
				}
			}
			if Filter(rules + "!" + artifact + "\n")(artifact) {
				t.Fatal("overrode custom exclusions")
			}
		})
	}
	if Filter(Ignore("go", false))("vendor/lib/lib.go") || Filter(Ignore("php", false))("vendor/lib.php") {
		t.Fatal("lost vendored sources")
	}
}
