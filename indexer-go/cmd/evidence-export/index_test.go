package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"go/token"
	"go/types"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	fixtureRepo   = "example/repo"
	fixtureCommit = "1111111111111111111111111111111111111111"
)

func fixtureRoot(t *testing.T) string {
	t.Helper()
	root, err := filepath.Abs("../../testdata/w3_semantics")
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func fixtureRecords(t *testing.T, root, pattern string) []EvidenceRecord {
	t.Helper()
	records, diagnostics, err := indexSnapshot(snapshot{root, fixtureRepo, fixtureCommit, nil}, pattern)
	if err != nil || len(diagnostics) != 0 {
		t.Fatalf("fixture extraction: error=%v, diagnostics=%+v", err, diagnostics)
	}
	return records
}

func fixtureJSONL(t *testing.T, root string) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := writeJSONL(&buf, fixtureRecords(t, root, "./...")); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestSemanticGolden(t *testing.T) {
	root := fixtureRoot(t)
	want, err := os.ReadFile(filepath.Join(root, "evidence.golden.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	got := fixtureJSONL(t, root)
	if !bytes.Equal(got, want) {
		actual, expected := bytes.Split(got, []byte{'\n'}), bytes.Split(want, []byte{'\n'})
		for i := range min(len(actual), len(expected)) {
			if !bytes.Equal(actual[i], expected[i]) {
				t.Fatalf("golden line %d:\n got %s\nwant %s", i+1, actual[i], expected[i])
			}
		}
		t.Fatalf("golden byte count = %d, want %d", len(got), len(want))
	}
	if repeat := fixtureJSONL(t, root); !bytes.Equal(got, repeat) {
		t.Fatal("independent extraction did not reproduce canonical bytes")
	}
	verifyFixtureRecords(t, root, got)
}

func verifyFixtureRecords(t *testing.T, root string, data []byte) {
	t.Helper()
	if !utf8.Valid(data) || bytes.HasPrefix(data, []byte{0xef, 0xbb, 0xbf}) ||
		bytes.ContainsRune(data, '\r') || !bytes.HasSuffix(data, []byte{'\n'}) {
		t.Fatal("expected UTF-8 JSONL with LF endings and final newline")
	}
	symbol := regexp.MustCompile("^symbol:example/repo@" + fixtureCommit +
		"/example\\.com/semantic(?:/dep)?/(?:function|method|type|interface|var|const)/(?:[A-Za-z_][A-Za-z_0-9]*(?:\\.[A-Za-z_][A-Za-z_0-9]*)?|init#[0-9]+)$")
	relations := map[string]int{}
	imports := map[string]bool{}
	declared, referenced := map[string]bool{}, map[string]bool{}
	previous := ""
	for line := range bytes.SplitSeq(bytes.TrimSuffix(data, []byte{'\n'}), []byte{'\n'}) {
		var compact bytes.Buffer
		if err := json.Compact(&compact, line); err != nil || !bytes.Equal(compact.Bytes(), line) {
			t.Fatalf("noncompact or invalid JSON: %q", line)
		}
		var record EvidenceRecord
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&record); err != nil {
			t.Fatal(err)
		}
		if record.SchemaVersion != "1.0-rc" || record.AnalysisMethod != "go.types" || record.EvidenceClass != "EXACT_STATIC" {
			t.Fatalf("wrong record metadata: %+v", record)
		}
		if previous >= record.EvidenceID {
			t.Fatal("IDs must be strictly ascending and unique")
		}
		previous = record.EvidenceID
		content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(record.Path)))
		if err != nil {
			t.Fatal(err)
		}
		lines := len(bytes.Split(bytes.TrimSuffix(content, []byte{'\n'}), []byte{'\n'}))
		if record.StartLine < 1 || record.EndLine < record.StartLine || record.EndLine > lines ||
			record.ArtifactHash != fmt.Sprintf("sha256:%x", sha256.Sum256(content)) {
			t.Fatalf("invalid source provenance: %+v", record)
		}
		relations[record.Relation]++
		switch record.Relation {
		case "DECLARES":
			if !symbol.MatchString(record.ObjectID) {
				t.Errorf("noncanonical declaration: %s", record.ObjectID)
			}
			declared[record.ObjectID] = true
		case "DEFINED_IN":
			if record.ObjectID != "file:example/repo@"+fixtureCommit+":"+record.Path {
				t.Errorf("wrong file ID: %s", record.ObjectID)
			}
		case "IMPORTS":
			imports[record.ObjectID] = true
		case "REFERENCES":
			if record.StartLine != record.EndLine {
				t.Error("reference should cite only its identifier line")
			}
			referenced[record.ObjectID] = true
		}
	}
	for target := range referenced {
		if !declared[target] {
			t.Errorf("reference targets an unindexed symbol: %s", target)
		}
	}
	if !reflect.DeepEqual(imports, map[string]bool{
		"package:example/repo@" + fixtureCommit + ":example.com/semantic/dep": true, "package:fmt": true,
	}) {
		t.Errorf("wrong import endpoints: %v", imports)
	}
	if len(relations) != 4 || relations["DECLARES"] == 0 || relations["DEFINED_IN"] == 0 ||
		relations["IMPORTS"] == 0 || relations["REFERENCES"] == 0 {
		t.Errorf("unexpected relations: %v", relations)
	}
}

func TestSubsetDoesNotScopeUnindexedImport(t *testing.T) {
	records := fixtureRecords(t, fixtureRoot(t), ".")
	found := false
	for _, r := range records {
		if r.Relation == "IMPORTS" && r.ObjectID == "package:example.com/semantic/dep" {
			found = true
		}
		if r.Relation == "REFERENCES" && strings.Contains(r.ObjectID, "/semantic/dep/") {
			t.Fatalf("unindexed reference: %+v", r)
		}
	}
	if !found {
		t.Fatal("dependency outside the selected universe should be unscoped")
	}
}

func TestSymbolIDsSurviveLineShifts(t *testing.T) {
	root := fixtureRoot(t)
	shifted := t.TempDir()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(shifted, rel)
		if entry.IsDir() {
			return os.MkdirAll(dst, 0755)
		}
		if entry.Name() != "go.mod" && !strings.HasSuffix(entry.Name(), ".go") {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".go") {
			data = append([]byte("\n\n\n"), data...)
		}
		return os.WriteFile(dst, data, 0644)
	})
	if err != nil {
		t.Fatal(err)
	}
	decls := func(records []EvidenceRecord) map[string]EvidenceRecord {
		result := map[string]EvidenceRecord{}
		for _, r := range records {
			if r.Relation == "DECLARES" {
				result[r.ObjectID] = r
			}
		}
		return result
	}
	before, after := decls(fixtureRecords(t, root, "./...")), decls(fixtureRecords(t, shifted, "./..."))
	if len(before) == 0 || len(before) != len(after) {
		t.Fatalf("declaration count changed: %d -> %d", len(before), len(after))
	}
	for id, r := range before {
		a := after[id]
		if a.Path != r.Path || a.StartLine != r.StartLine+3 || a.EvidenceID == r.EvidenceID {
			t.Errorf("line shift changed symbol identity or preserved site identity: %s", id)
		}
	}
}

func TestNonPackageObjectsHaveNoSymbolID(t *testing.T) {
	pkg := types.NewPackage("example.com/semantic", "semantic")
	for _, obj := range []types.Object{
		nil,
		types.NewVar(token.NoPos, pkg, "local", types.Typ[types.Int]),
		types.NewField(token.NoPos, pkg, "Field", types.Typ[types.Int], false),
		types.Universe.Lookup("len"),
	} {
		if id, err := (snapshot{}).symbolIDForObject(obj); id != "" || err == nil {
			t.Errorf("unexpected symbol %q for %v", id, obj)
		}
	}
}

func TestCLIStatus(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal("Git is required to verify the exporter CLI:", err)
	}
	root := t.TempDir()
	gitRun := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(git, append([]string{"-C", root, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "-c", "commit.gpgsign=false", "-c", "core.autocrlf=false"}, args...)...)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, path), []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}
	gitRun("init", "-q")
	write("go.mod", "module example.com/broken\n\ngo 1.26.6\n")
	write(".gitignore", "ignored.go\n")
	write("broken.go", "package broken\n\nfunc Broken() int { return \"bad\" }\n")
	gitRun("add", ".")
	gitRun("commit", "-qm", "fixture")
	commit := gitRun("rev-parse", "HEAD")
	diagPath := filepath.Join(t.TempDir(), "diagnostics.json")

	check := func(repo, sha, status string, wantCode int) (DiagnosticsEnvelope, []byte) {
		t.Helper()
		var out, stderr bytes.Buffer
		args := []string{"-repo", repo, "-repo-id", fixtureRepo, "-commit", sha, "-diag-out", diagPath}
		if got := run(args, &out, &stderr); got != wantCode {
			t.Fatalf("exit = %d, want %d; %s", got, wantCode, stderr.String())
		}
		data, err := os.ReadFile(diagPath)
		if err != nil {
			t.Fatal(err)
		}
		var env DiagnosticsEnvelope
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatal(err)
		}
		if env.Status != status || env.SchemaVersion != "1.0-rc" || (status != "complete" && len(env.Diagnostics) == 0) ||
			(status == "failed" && out.Len() != 0) {
			t.Fatalf("wrong diagnostics/output: %s / %q", data, out.String())
		}
		return env, out.Bytes()
	}
	t.Run("partial_type_error", func(t *testing.T) {
		env, out := check(root, commit, "partial", 1)
		var located bool
		for _, d := range env.Diagnostics {
			located = located || d.Stage == "typecheck" && d.Path != nil && *d.Path == "broken.go" &&
				d.Line != nil && *d.Line == 3
			if strings.Contains(d.Message, root) {
				t.Errorf("diagnostic leaked root: %s", d.Message)
			}
		}
		if !located || !bytes.Contains(out, []byte("/function/Broken")) {
			t.Fatalf("expected relative diagnostic and valid declaration: %+v / %s", env, out)
		}
		first, err := os.ReadFile(diagPath)
		if err != nil {
			t.Fatal(err)
		}
		check(root, commit, "partial", 1)
		second, err := os.ReadFile(diagPath)
		if err != nil || !bytes.Equal(first, second) {
			t.Fatalf("nondeterministic diagnostics, read error: %v", err)
		}
	})
	t.Run("commit_mismatch", func(t *testing.T) { check(root, fixtureCommit, "failed", 2) })
	t.Run("invalid_path", func(t *testing.T) { check(filepath.Join(root, "missing"), commit, "failed", 2) })
	t.Run("dirty_work_tree", func(t *testing.T) {
		write("untracked.txt", "untracked")
		check(root, commit, "failed", 2)
		if err := os.Remove(filepath.Join(root, "untracked.txt")); err != nil {
			t.Fatal(err)
		}
	})
	write("broken.go", "package broken\n\n//line phantom.go:500\nfunc Fixed() int { return 1 }\n")
	gitRun("add", "broken.go")
	gitRun("commit", "-qm", "fix fixture")
	commit = gitRun("rev-parse", "HEAD")
	t.Run("complete_physical_source", func(t *testing.T) {
		env, out := check(root, commit, "complete", 0)
		if len(env.Diagnostics) != 0 || len(bytes.Split(bytes.TrimSpace(out), []byte{'\n'})) != 2 {
			t.Fatalf("expected a clean declaration pair: %+v / %s", env, out)
		}
		for line := range bytes.SplitSeq(bytes.TrimSpace(out), []byte{'\n'}) {
			var r EvidenceRecord
			if err := json.Unmarshal(line, &r); err != nil {
				t.Fatal(err)
			}
			if r.Path != "broken.go" || r.StartLine != 4 || r.EndLine != 4 {
				t.Fatalf("expected physical location, got %+v", r)
			}
		}
	})
	t.Run("ignored_source", func(t *testing.T) {
		write("ignored.go", "package broken\n\nfunc Ignored() int { return 1 }\n")
		env, out := check(root, commit, "partial", 1)
		if len(env.Diagnostics) != 1 || env.Diagnostics[0].Path == nil ||
			*env.Diagnostics[0].Path != "ignored.go" || bytes.Contains(out, []byte("/function/Ignored")) {
			t.Fatal("ignored source received commit-scoped evidence")
		}
	})
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) {
	return 0, io.ErrClosedPipe
}

func TestWriteJSONLPropagatesOutputFailure(t *testing.T) {
	if err := writeJSONL(failingWriter{}, []EvidenceRecord{{EvidenceID: "ev_test"}}); !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("expected write failure, got %v", err)
	}
}
