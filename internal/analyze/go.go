package analyze

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"strconv"
	"strings"
)

// Parse Go syntax only. Never resolve imports, evaluate build tags or invoke go.
func (d *detector) goSource(file, body string) {
	tree, e := parser.ParseFile(token.NewFileSet(), file, body, parser.SkipObjectResolution)
	if e != nil {
		d.issue("unknown", "source-parse", file, "Review Go syntax before relying on entrypoint detection.")
		return
	}
	for _, imp := range tree.Imports {
		dep, _ := strconv.Unquote(imp.Path.Value)
		if dep != "net/http" {
			d.dependency(dep, file)
		}
	}
	ast.Inspect(tree, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.FuncDecl:
			if tree.Name.Name == "main" && n.Recv == nil && n.Name.Name == "main" {
				d.fact("entrypoint", "Go main", file)
				dir := path.Dir(file)
				if dir == "." {
					d.fact("build", "go build .", file)
				} else if simpleDir.MatchString(dir) {
					d.fact("build", "go build ./"+dir, file)
				}
			}
		case *ast.CallExpr:
			sel, ok := n.Fun.(*ast.SelectorExpr)
			if !ok || len(n.Args) == 0 {
				return true
			}
			lit, ok := n.Args[0].(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			value, _ := strconv.Unquote(lit.Value)
			switch sel.Sel.Name {
			case "Getenv", "LookupEnv":
				if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "os" && keyName.MatchString(value) {
					d.variable(value, file).referenced = true
					d.fact("reference", value, file)
				}
			case "ListenAndServe", "ListenAndServeTLS", "Run", "Listen":
				d.network(file, "listen("+value)
				if strings.HasPrefix(sel.Sel.Name, "ListenAndServe") {
					d.dependency("net/http", file)
				}
			case "HandleFunc", "Handle", "GET", "Get":
				d.network(file, value)
			case "MkdirAll", "OpenFile", "Create":
				if dataPath.MatchString(lit.Value) {
					d.fact("storage", "local file writes", file)
				}
			}
		}
		return true
	})
}
