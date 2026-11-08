package main

import (
	"crypto/sha256"
	"fmt"
	"path/filepath"
	"regexp"
	"testing"
)

func TestCountTotalLines(t *testing.T) {
	tests := []struct {
		name     string
		content  []byte
		expected int
	}{
		{"empty", []byte(""), 0},
		{"single_line_no_newline", []byte("package main"), 1},
		{"single_line_with_newline", []byte("package main\n"), 1},
		{"two_lines_no_trailing_newline", []byte("package main\nvar x = 1"), 2},
		{"two_lines_with_trailing_newline", []byte("package main\nvar x = 1\n"), 2},
		{"multiple_lines_with_newline", []byte("line1\nline2\nline3\n"), 3},
		{"multiple_lines_no_trailing_newline", []byte("line1\nline2\nline3"), 3},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := countTotalLines(tt.content)
			if got != tt.expected {
				t.Errorf("countTotalLines() = %d, expected %d", got, tt.expected)
			}
		})
	}
}

func TestNormalizeRepoPath(t *testing.T) {
	repoDir := filepath.Join("C:", "Users", "TestUser", "repo")

	t.Run("valid_subpath", func(t *testing.T) {
		absPath := filepath.Join(repoDir, "pkg", "service", "file.go")
		got, err := normalizeRepoPath(absPath, repoDir)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		expected := "pkg/service/file.go"
		if got != expected {
			t.Errorf("normalizeRepoPath() = %s, expected %s", got, expected)
		}
	})

	t.Run("reject_parent_traversal", func(t *testing.T) {
		absPath := filepath.Join("C:", "Users", "TestUser", "other", "file.go")
		_, err := normalizeRepoPath(absPath, repoDir)
		if err == nil {
			t.Error("expected error for path outside repo, got nil")
		}
	})
}

func TestComputeEvidenceID(t *testing.T) {
	record := EvidenceRecord{
		RepoID: "r", CommitSHA: fixtureCommit, Relation: "DECLARES",
		SubjectID: "package:p", ObjectID: "symbol:s", Path: "p.go",
		StartLine: 1, EndLine: 2, AnalysisMethod: "go.types",
	}
	want := "ev_" + fmt.Sprintf("%x", sha256.Sum256([]byte("r\n1111111111111111111111111111111111111111\nDECLARES\npackage:p\nsymbol:s\np.go\n1\n2\ngo.types")))
	if got := computeEvidenceID(record); got != want || computeEvidenceID(record) != got {
		t.Fatalf("hash = %s, want %s", got, want)
	}
	for name, change := range map[string]func(*EvidenceRecord){
		"relation": func(r *EvidenceRecord) { r.Relation = "REFERENCES" },
		"endpoint": func(r *EvidenceRecord) { r.ObjectID = "symbol:t" },
		"range":    func(r *EvidenceRecord) { r.EndLine++ },
		"method":   func(r *EvidenceRecord) { r.AnalysisMethod = "CHA" },
	} {
		t.Run(name, func(t *testing.T) {
			modified := record
			change(&modified)
			if computeEvidenceID(modified) == want {
				t.Fatal("identity did not change")
			}
		})
	}
	record.ArtifactHash = "another hash"
	record.SchemaVersion = "another version"
	record.EvidenceClass = "another class"
	if computeEvidenceID(record) != want {
		t.Fatal("metadata changed evidence identity")
	}
}

func TestComputeArtifactHash(t *testing.T) {
	pattern := regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)
	content := []byte("package main\n\nfunc main() {}\n")
	hash := computeArtifactHash(content)

	if !pattern.MatchString(hash) {
		t.Errorf("computeArtifactHash() format mismatch: got %s", hash)
	}
}
