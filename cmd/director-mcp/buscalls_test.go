package main

// bus-calls.tsv lists every call this package makes on the nats.go and
// jetstream APIs that can put something on the wire, with the stream or bucket
// it names. These tests type-check the package's own sources and fail when a
// function's calls, or their count, differ from the list, or a row lacks a
// stream or bucket that a call spells as a constant. The rest of that column,
// including every call on a handle already looked up, is kept by hand.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/constant"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
)

const busCallsFile = "bus-calls.tsv"

// localMethods are methods of the two client libraries that name no stream or
// bucket: they read what the client already holds, page a listing whose request
// has its own row, or end the connection. Anything not named here needs a row.
var localMethods = map[string]bool{
	"Conn.Close":               true,
	"Conn.Drain":               true,
	"Conn.IsClosed":            true,
	"Conn.LastError":           true,
	"Conn.ConnectedServerName": true,
	"Conn.SetReconnectHandler": true,
	"Consumer.CachedInfo":      true,
	"Stream.CachedInfo":        true,
	"Header.Get":               true,
	"Header.Set":               true,
	"Msg.Data":                 true,
	"Msg.Metadata":             true,
	"MessageBatch.Error":       true,
	"MessageBatch.Messages":    true,
	"KeyValueEntry.Revision":   true,
	"KeyValueEntry.Value":      true,
	"JetStreamError.APIError":  true,
	"ConsumerInfoLister.Info":  true,
	"ConsumerInfoLister.Err":   true,
	"ConsumerNameLister.Name":  true,
	"ConsumerNameLister.Err":   true,
	"StreamInfoLister.Info":    true,
	"StreamInfoLister.Err":     true,
	"StreamNameLister.Name":    true,
	"StreamNameLister.Err":     true,
}

// busCalls returns, per "function|Type.Method", how many places in the
// package's non-test sources use that method, and the constant names those
// calls pass: the stream or bucket, where the call site spells it as a constant.
func busCalls(t *testing.T) (map[string]int, map[string][]string) {
	t.Helper()
	cmd := exec.Command("go", "list", "-export", "-deps", "-json=ImportPath,Export,GoFiles", ".")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("go list: %v\n%s", err, stderr.String())
	}
	type pkg struct {
		ImportPath, Export string
		GoFiles            []string
	}
	exports := map[string]string{}
	var self pkg
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p pkg
		if err := dec.Decode(&p); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("go list output: %v", err)
		}
		exports[p.ImportPath] = p.Export
		self = p // -deps lists the named package last
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, name := range self.GoFiles {
		f, err := parser.ParseFile(fset, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	conf := types.Config{Importer: importer.ForCompiler(fset, "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(exports[path])
	})}
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}, Types: map[ast.Expr]types.TypeAndValue{}}
	if _, err := conf.Check(self.ImportPath, fset, files, info); err != nil {
		t.Fatalf("type check: %v", err)
	}
	found := map[string]int{}
	named := map[string][]string{}
	for _, f := range files {
		for _, decl := range f.Decls {
			where := "(package)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = fn.Name.Name
				if fn.Recv != nil {
					where = strings.TrimPrefix(types.ExprString(fn.Recv.List[0].Type), "*") + "." + where
				}
			}
			// A call is visited before its selector, so its arguments are at hand.
			args := map[*ast.SelectorExpr][]ast.Expr{}
			ast.Inspect(decl, func(n ast.Node) bool {
				if c, ok := n.(*ast.CallExpr); ok {
					if sel, ok := c.Fun.(*ast.SelectorExpr); ok {
						args[sel] = c.Args
					}
				}
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				s := info.Selections[sel]
				if s == nil || s.Kind() == types.FieldVal {
					return true
				}
				m := s.Obj().(*types.Func)
				if m.Pkg() == nil || !strings.HasPrefix(m.Pkg().Path(), "github.com/nats-io/nats.go") {
					return true
				}
				recv := s.Recv()
				if p, ok := recv.(*types.Pointer); ok {
					recv = p.Elem()
				}
				typ, ok := recv.(*types.Named)
				if !ok {
					return true
				}
				call := typ.Obj().Name() + "." + m.Name()
				if localMethods[call] {
					return true
				}
				found[where+"|"+call]++
				// The lookups and consumer calls take the name right after the context.
				if a := args[sel]; typ.Obj().Name() == "JetStream" && !strings.HasPrefix(m.Name(), "Publish") && len(a) > 1 {
					if v := info.Types[a[1]].Value; v != nil && v.Kind() == constant.String {
						named[where+"|"+call] = append(named[where+"|"+call], constant.StringVal(v))
					}
				}
				return true
			})
		}
	}
	return found, named
}

// listedBusCalls reads bus-calls.tsv: function, call, count, stream or bucket.
func listedBusCalls(t *testing.T) (map[string]int, map[string]string) {
	t.Helper()
	body, err := os.ReadFile(busCallsFile)
	if err != nil {
		t.Fatalf("the list of bus calls: %v", err)
	}
	listed := map[string]int{}
	column := map[string]string{}
	for i, line := range strings.Split(strings.TrimRight(string(body), "\n"), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cols := strings.Split(line, "\t")
		if len(cols) != 4 || strings.TrimSpace(cols[3]) == "" {
			t.Fatalf("%s line %d: want function, call, count and stream or bucket, tab-separated: %q", busCallsFile, i+1, line)
		}
		n, err := strconv.Atoi(cols[2])
		if err != nil || n < 1 {
			t.Fatalf("%s line %d: count %q", busCallsFile, i+1, cols[2])
		}
		key := cols[0] + "|" + cols[1]
		if _, dup := listed[key]; dup {
			t.Fatalf("%s line %d: %s is listed twice", busCallsFile, i+1, key)
		}
		listed[key] = n
		column[key] = cols[3]
	}
	return listed, column
}

// busNameDrift reports a row whose fourth column lacks a name that a call site
// passes as a constant.
func busNameDrift(named map[string][]string, column map[string]string) []string {
	var drift []string
	for k, names := range named {
		for _, name := range names {
			if !strings.Contains(column[k], name) {
				drift = append(drift, fmt.Sprintf("%s: the call names %s, the row says %q", k, name, column[k]))
			}
		}
	}
	sort.Strings(drift)
	return drift
}

// busCallDrift says where the code and the list disagree, one line each.
func busCallDrift(found, listed map[string]int) []string {
	var drift []string
	for k, n := range found {
		if listed[k] != n {
			drift = append(drift, fmt.Sprintf("%s: %d in the code, %d listed", k, n, listed[k]))
		}
	}
	for k, n := range listed {
		if _, ok := found[k]; !ok {
			drift = append(drift, fmt.Sprintf("%s: 0 in the code, %d listed", k, n))
		}
	}
	sort.Strings(drift)
	return drift
}

func TestEveryBusCallHasARowOnTheList(t *testing.T) {
	found, named := busCalls(t)
	listed, column := listedBusCalls(t)
	if len(named) == 0 {
		t.Fatal("no call was found to pass a constant name, so the fourth column was checked against nothing")
	}
	t.Logf("%d of %d rows have a constant name to check", len(named), len(listed))
	for _, d := range busNameDrift(named, column) {
		t.Errorf("wrong stream or bucket in %s: %s", busCallsFile, d)
	}
	for _, d := range busCallDrift(found, listed) {
		t.Errorf("bus call not matching %s: %s. Add, remove or recount the row for that function and call, "+
			"and read the call site for its stream or bucket, which no test checks", busCallsFile, d)
	}
}

// The comparison itself: an added call, a second use of a listed one and a row
// left behind are each reported.
func TestBusCallDriftIsReported(t *testing.T) {
	listed := map[string]int{"f|Stream.Info": 1, "gone|KeyValue.Put": 1}
	found := map[string]int{"f|Stream.Info": 2, "g|JetStream.Publish": 1}
	want := []string{
		"f|Stream.Info: 2 in the code, 1 listed",
		"gone|KeyValue.Put: 0 in the code, 1 listed",
		"g|JetStream.Publish: 1 in the code, 0 listed",
	}
	got := busCallDrift(found, listed)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("drift = %q, want %q", got, want)
	}
}

// A row naming the wrong bucket is reported; a row that has each name is not.
func TestBusNameDriftIsReported(t *testing.T) {
	named := map[string][]string{"f|JetStream.KeyValue": {"AGENT_STATE"}, "g|JetStream.Stream": {"AGENT_INBOX", "AGENT_AUDIT"}}
	column := map[string]string{"f|JetStream.KeyValue": "AGENT_INBOX", "g|JetStream.Stream": "AGENT_AUDIT, AGENT_INBOX"}
	want := `f|JetStream.KeyValue: the call names AGENT_STATE, the row says "AGENT_INBOX"`
	if got := strings.Join(busNameDrift(named, column), "\n"); got != want {
		t.Errorf("drift = %q, want %q", got, want)
	}
}
