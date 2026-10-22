package rating_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Phase 2 acceptance (section 13.2, rule 15.2): rating is a pure library.
// It may import only the standard library's pure packages, decimal math,
// and Metra's own pure packages, and it never reads the clock.

var allowedImports = map[string]bool{
	"errors":                        true,
	"fmt":                           true,
	"math":                          true,
	"math/big":                      true,
	"slices":                        true,
	"sort":                          true,
	"strings":                       true,
	"time":                          true, // time.Time as data only; see the clock check below
	"github.com/shopspring/decimal": true,
	"github.com/untamedbilal/metra/internal/money":             true,
	"github.com/untamedbilal/metra/internal/platform/validate": true,
}

// Clock reads are forbidden: time must come in as data.
var forbiddenTimeFuncs = map[string]bool{"Now": true, "Since": true, "Until": true, "Tick": true, "After": true, "NewTimer": true, "NewTicker": true}

func ratingSources(t *testing.T) map[string]*ast.File {
	t.Helper()
	entries, err := os.ReadDir(".")
	require.NoError(t, err)
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	for _, e := range entries {
		name := e.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, name, nil, 0)
		require.NoError(t, err)
		files[name] = f
	}
	require.NotEmpty(t, files)
	return files
}

func TestRatingImportsOnlyPurePackages(t *testing.T) {
	for name, f := range ratingSources(t) {
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			require.NoError(t, err)
			assert.True(t, allowedImports[path], "%s imports %q: rating must stay pure (no I/O, no database, no ingest or invoice)", name, path)
		}
	}
}

func TestRatingNeverReadsTheClock(t *testing.T) {
	for name, f := range ratingSources(t) {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); ok && pkg.Name == "time" && forbiddenTimeFuncs[sel.Sel.Name] {
				t.Errorf("%s calls time.%s: pass time in as data (rule 15.2)", name, sel.Sel.Name)
			}
			return true
		})
	}
}
