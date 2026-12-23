package main

// bus-calls.tsv lists every call this package makes on the nats.go and
// jetstream APIs that can put something on the wire, with the stream or bucket
// it names. These tests type-check the package's own sources and fail when a
// function's calls, or their count, differ from the list. The stream or bucket
// column is not checked against the code; it is kept by hand.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"go/ast"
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
// package's non-test sources use that method.
func busCalls(t *testing.T) map[string]int {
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
	info := &types.Info{Selections: map[*ast.SelectorExpr]*types.Selection{}}
	if _, err := conf.Check(self.ImportPath, fset, files, info); err != nil {
		t.Fatalf("type check: %v", err)
	}
	found := map[string]int{}
	for _, f := range files {
		for _, decl := range f.Decls {
			where := "(package)"
			if fn, ok := decl.(*ast.FuncDecl); ok {
				where = fn.Name.Name
				if fn.Recv != nil {
					where = strings.TrimPrefix(types.ExprString(fn.Recv.List[0].Type), "*") + "." + where
				}
			}
			ast.Inspect(decl, func(n ast.Node) bool {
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
				named, ok := recv.(*types.Named)
				if !ok {
					return true
				}
				call := named.Obj().Name() + "." + m.Name()
				if !localMethods[call] {
					found[where+"|"+call]++
				}
				return true
			})
		}
	}
	return found
}

// listedBusCalls reads bus-calls.tsv: function, call, count, stream or bucket.
func listedBusCalls(t *testing.T) map[string]int {
	t.Helper()
	body, err := os.ReadFile(busCallsFile)
	if err != nil {
		t.Fatalf("the list of bus calls: %v", err)
	}
	listed := map[string]int{}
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
	}
	return listed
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
	for _, d := range busCallDrift(busCalls(t), listedBusCalls(t)) {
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
