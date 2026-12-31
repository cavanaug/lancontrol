package drivers

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
)

func TestDeviceDriversUseSharedTransports(t *testing.T) {
	files := token.NewFileSet()
	err := filepath.WalkDir(".", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		var httpName string
		for _, imported := range file.Imports {
			name := strings.Trim(imported.Path.Value, `"`)
			switch {
			case name == "net/http":
				httpName = "http"
				if imported.Name != nil {
					httpName = imported.Name.Name
				}
			case strings.HasSuffix(name, "/transport/arubassh"),
				strings.HasSuffix(name, "/transport/openwrtssh"),
				strings.HasPrefix(name, "github.com/scrapli/"),
				name == "golang.org/x/crypto/ssh":
				t.Errorf("%s: use sshmgmt to open device SSH sessions", files.Position(imported.Pos()))
			}
		}
		if httpName == "" {
			return nil
		}
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			receiver, named := sel.X.(*ast.Ident)
			switch sel.Sel.Name {
			case "Do":
				// Device requests must supply a description. A local
				// sync.Once callback is unrelated to a request.
				if len(call.Args) == 1 {
					if _, callback := call.Args[0].(*ast.FuncLit); !callback {
						t.Errorf("%s: use webmgmt.Do with a request description", files.Position(call.Pos()))
					}
				}
			case "Get", "Head", "Post", "PostForm":
				if named && receiver.Name == httpName {
					t.Errorf("%s: use webmgmt.Do with a request description", files.Position(call.Pos()))
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
