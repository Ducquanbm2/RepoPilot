package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

const (
	schemaVersion  = "1.0-rc"
	analysisMethod = "go.types"
	evidenceClass  = "EXACT_STATIC"
)

type EvidenceRecord struct {
	EvidenceID     string `json:"evidence_id"`
	RepoID         string `json:"repo_id"`
	CommitSHA      string `json:"commit_sha"`
	Path           string `json:"path"`
	StartLine      int    `json:"start_line"`
	EndLine        int    `json:"end_line"`
	SubjectID      string `json:"subject_id"`
	ObjectID       string `json:"object_id"`
	Relation       string `json:"relation"`
	AnalysisMethod string `json:"analysis_method"`
	EvidenceClass  string `json:"evidence_class"`
	ArtifactHash   string `json:"artifact_hash"`
	SchemaVersion  string `json:"schema_version"`
}

type DiagnosticItem struct {
	Stage    string  `json:"stage"`
	Package  *string `json:"package"`
	Path     *string `json:"path"`
	Line     *int    `json:"line"`
	Column   *int    `json:"column"`
	Severity string  `json:"severity"`
	Message  string  `json:"message"`
}

type DiagnosticsEnvelope struct {
	RepoID        string           `json:"repo_id"`
	CommitSHA     string           `json:"commit_sha"`
	Status        string           `json:"status"`
	Diagnostics   []DiagnosticItem `json:"diagnostics"`
	SchemaVersion string           `json:"schema_version"`
}

func countTotalLines(content []byte) int {
	lines := bytes.Count(content, []byte{'\n'})
	if len(content) != 0 && content[len(content)-1] != '\n' {
		lines++
	}
	return lines
}

func validIDText(s string) bool {
	return utf8.ValidString(s) && strings.IndexFunc(s, unicode.IsControl) == -1
}

func normalizeRepoPath(absPath, repoDir string) (string, error) {
	rel, err := filepath.Rel(repoDir, absPath)
	if err != nil {
		return "", fmt.Errorf("source is not relative to the repository")
	}
	slash := filepath.ToSlash(rel)
	if !fs.ValidPath(slash) || slash == "." || !validIDText(slash) ||
		strings.Contains(slash, "\\") || drivePath.MatchString(slash) {
		return "", fmt.Errorf("source is outside the repository or its path is not canonical")
	}
	return slash, nil
}

var drivePath = regexp.MustCompile("^[a-zA-Z]:")

func computeArtifactHash(content []byte) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256(content))
}

func computeEvidenceID(record EvidenceRecord) string {
	core := strings.Join([]string{
		record.RepoID, record.CommitSHA, record.Relation, record.SubjectID, record.ObjectID,
		record.Path, strconv.Itoa(record.StartLine), strconv.Itoa(record.EndLine), record.AnalysisMethod,
	}, "\n")
	return fmt.Sprintf("ev_%x", sha256.Sum256([]byte(core)))
}

func writeJSONL(out io.Writer, records []EvidenceRecord) error {
	slices.SortFunc(records, func(a, b EvidenceRecord) int {
		return strings.Compare(a.EvidenceID, b.EvidenceID)
	})
	enc := json.NewEncoder(out)
	for _, record := range records {
		if err := enc.Encode(record); err != nil {
			return err
		}
	}
	return nil
}

func redactRoot(root, message string) string {
	for _, sep := range []string{"/", "\\"} {
		for _, path := range []string{root, filepath.ToSlash(root)} {
			message = strings.ReplaceAll(message, path+sep, "")
		}
	}
	return strings.ReplaceAll(message, root, ".")
}

var sourcePosition = regexp.MustCompile("^(.+?):([0-9]+)(?::([0-9]+))?$")

func diagnosticPosition(root, pos string) (*string, *int, *int) {
	if pos == "" || pos == "-" {
		return nil, nil, nil
	}
	var line, column *int
	if match := sourcePosition.FindStringSubmatch(pos); match != nil {
		pos = match[1]
		if n, err := strconv.Atoi(match[2]); err == nil {
			line = &n
		}
		if n, err := strconv.Atoi(match[3]); err == nil {
			column = &n
		}
	}
	if !filepath.IsAbs(pos) {
		pos = filepath.Join(root, pos)
	}
	path, err := normalizeRepoPath(pos, root)
	if err != nil {
		return nil, line, column
	}
	return &path, line, column
}

func sortDiagnostics(items []DiagnosticItem) []DiagnosticItem {
	// Use the wire fields as a total ordering, including the distinction
	// between unavailable and present source coordinates.
	unique := make(map[string]DiagnosticItem)
	for _, item := range items {
		key, _ := json.Marshal(item) // This struct contains only JSON primitives.
		unique[string(key)] = item
	}
	keys := make([]string, 0, len(unique))
	for key := range unique {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	result := make([]DiagnosticItem, 0, len(keys))
	for _, key := range keys {
		result = append(result, unique[key])
	}
	return result
}
