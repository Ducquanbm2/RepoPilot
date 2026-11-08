package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var commitPattern = regexp.MustCompile("^[a-f0-9]{40}$")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("evidence-export", flag.ContinueOnError)
	flags.SetOutput(stderr)
	repo := flags.String("repo", "", "Target Git repository root (required)")
	repoID := flags.String("repo-id", "", "Canonical repository identity (required)")
	commit := flags.String("commit", "", "Full expected commit SHA (required)")
	diagPath := flags.String("diag-out", "", "Diagnostics JSON file (required)")
	pattern := flags.String("pattern", "./...", "Go package pattern")
	if err := flags.Parse(args); err != nil {
		if err == flag.ErrHelp {
			return 0
		}
		return 2
	}

	env := DiagnosticsEnvelope{
		RepoID: *repoID, CommitSHA: *commit, Status: "failed",
		SchemaVersion: schemaVersion, Diagnostics: []DiagnosticItem{},
	}
	report := func() int {
		if *diagPath == "" {
			fmt.Fprintln(stderr, env.Diagnostics[0].Message)
			return 2
		}
		data, err := json.MarshalIndent(env, "", "  ")
		if err == nil {
			err = os.MkdirAll(filepath.Dir(*diagPath), 0755)
		}
		if err == nil {
			err = os.WriteFile(*diagPath, append(data, '\n'), 0644)
		}
		if err != nil {
			fmt.Fprintf(stderr, "write diagnostics: %v\n", err)
			return 2
		}
		switch env.Status {
		case "complete":
			return 0
		case "partial":
			return 1
		default:
			return 2
		}
	}
	fail := func(stage, message string) int {
		env.Status = "failed"
		env.Diagnostics = []DiagnosticItem{{Stage: stage, Severity: "error", Message: message}}
		return report()
	}
	if *repo == "" || strings.TrimSpace(*repoID) == "" || *diagPath == "" ||
		!validIDText(*repoID) || !commitPattern.MatchString(*commit) || flags.NArg() != 0 {
		return fail("load", "require -repo, a nonempty -repo-id without control characters, -diag-out, and a full lowercase -commit SHA")
	}

	root, tracked, err := verifySnapshot(*repo, *commit)
	if err != nil {
		return fail("load", err.Error())
	}
	records, diagnostics, err := indexSnapshot(snapshot{root, *repoID, *commit, tracked}, *pattern)
	if err != nil {
		return fail("load", redactRoot(root, err.Error()))
	}
	if err := writeJSONL(stdout, records); err != nil {
		return fail("output", "could not write evidence JSONL: "+redactRoot(root, err.Error()))
	}
	env.Status = "complete"
	if len(diagnostics) != 0 {
		env.Status = "partial"
	}
	env.Diagnostics = diagnostics
	return report()
}

func verifySnapshot(repo, commit string) (string, map[string]bool, error) {
	root, err := filepath.Abs(repo)
	if err == nil {
		root, err = filepath.EvalSymlinks(root)
	}
	if err != nil {
		return "", nil, fmt.Errorf("cannot resolve repository root")
	}
	git := func(args ...string) ([]byte, error) {
		return exec.Command("git", append([]string{"-C", root}, args...)...).Output()
	}
	inside, err := git("rev-parse", "--is-inside-work-tree")
	prefix, prefixErr := git("rev-parse", "--show-prefix")
	if err != nil || strings.TrimSpace(string(inside)) != "true" ||
		prefixErr != nil || len(bytes.TrimRight(prefix, "\r\n")) != 0 {
		return "", nil, fmt.Errorf("-repo must name the root of a Git work tree")
	}
	dirty, err := git("status", "--porcelain", "--untracked-files=all", "--ignore-submodules=none")
	if err != nil || len(dirty) != 0 {
		return "", nil, fmt.Errorf("Git work tree must be clean and readable")
	}
	head, err := git("rev-parse", "HEAD")
	if err != nil || strings.TrimSpace(string(head)) != commit {
		return "", nil, fmt.Errorf("commit SHA mismatch: expected %s, HEAD is %q", commit, strings.TrimSpace(string(head)))
	}
	paths, err := git("ls-tree", "-r", "--name-only", "-z", commit)
	if err != nil {
		return "", nil, fmt.Errorf("cannot list files in the requested commit")
	}
	tracked := make(map[string]bool)
	for _, path := range bytes.Split(paths, []byte{0}) {
		if len(path) != 0 {
			tracked[string(path)] = true
		}
	}
	return root, tracked, nil
}
