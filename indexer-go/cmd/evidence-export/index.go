package main

import (
	"cmp"
	"fmt"
	"go/ast"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/packages"
)

type snapshot struct {
	root, repoID, commit string
	tracked              map[string]bool // nil for extraction fixtures without Git
}

func (s snapshot) packageID(path string) string {
	return "package:" + s.repoID + "@" + s.commit + ":" + path
}

func (s snapshot) fileID(path string) string {
	return "file:" + s.repoID + "@" + s.commit + ":" + path
}

func (s snapshot) symbolID(pkg, kind, name string) string {
	return "symbol:" + s.repoID + "@" + s.commit + "/" + pkg + "/" + kind + "/" + name
}

func canonicalObject(obj types.Object) types.Object {
	if f, ok := obj.(*types.Func); ok {
		return f.Origin()
	}
	return obj
}

func (s snapshot) symbolIDForObject(obj types.Object) (string, error) {
	if obj == nil || obj.Pkg() == nil || obj.Name() == "_" {
		return "", fmt.Errorf("missing canonical package object")
	}
	obj = canonicalObject(obj)
	pkg, name := obj.Pkg(), obj.Name()
	kind := ""
	if f, ok := obj.(*types.Func); ok && f.Signature().Recv() != nil {
		recv := types.Unalias(f.Signature().Recv().Type())
		if ptr, ok := recv.(*types.Pointer); ok {
			recv = types.Unalias(ptr.Elem())
		}
		named, ok := recv.(*types.Named)
		if !ok || named.Origin().Obj().Pkg() != pkg {
			return "", fmt.Errorf("receiver is not a canonical named type in this package")
		}
		owner := named.Origin().Obj()
		if pkg.Scope().Lookup(owner.Name()) != owner {
			return "", fmt.Errorf("receiver owner is not in package scope")
		}
		return s.symbolID(pkg.Path(), "method", owner.Name()+"."+name), nil
	}

	if pkg.Scope().Lookup(name) != obj {
		return "", fmt.Errorf("object is not in package scope")
	}
	switch obj := obj.(type) {
	case *types.Func:
		kind = "function"
	case *types.TypeName:
		kind = "type"
		if types.IsInterface(obj.Type()) {
			kind = "interface"
		}
	case *types.Var:
		kind = "var"
	case *types.Const:
		kind = "const"
	default:
		return "", fmt.Errorf("unsupported package object %T", obj)
	}
	return s.symbolID(pkg.Path(), kind, name), nil
}

type sourceFile struct {
	pkg   *packages.Package
	tree  *ast.File
	path  string
	lines int
	hash  string
}

type semanticIndex struct {
	snapshot
	files       []sourceFile
	packages    map[string]string
	targets     map[types.Object]string
	symbols     map[string]bool
	owners      map[ast.Node]string
	records     map[string]EvidenceRecord
	diagnostics []DiagnosticItem
}

func indexSnapshot(s snapshot, pattern string) ([]EvidenceRecord, []DiagnosticItem, error) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.LoadSyntax, Dir: s.root}, pattern)
	if err != nil {
		return nil, nil, fmt.Errorf("load packages: %w", err)
	}
	if len(pkgs) == 0 {
		return nil, nil, fmt.Errorf("pattern matched no packages")
	}

	index := semanticIndex{
		snapshot: s,
		packages: make(map[string]string),
		targets:  make(map[types.Object]string),
		symbols:  make(map[string]bool),
		owners:   make(map[ast.Node]string),
		records:  make(map[string]EvidenceRecord),
	}
	for _, pkg := range pkgs {
		index.addPackage(pkg)
	}
	slices.SortFunc(index.files, func(a, b sourceFile) int {
		return cmp.Or(cmp.Compare(a.pkg.PkgPath, b.pkg.PkgPath), cmp.Compare(a.path, b.path))
	})

	initOrdinals := make(map[string]int)
	for _, file := range index.files {
		ordinal := initOrdinals[file.pkg.PkgPath]
		file.declarations(func(node ast.Node, names []*ast.Ident) {
			index.declare(file, node, names, &ordinal)
		})
		initOrdinals[file.pkg.PkgPath] = ordinal
	}
	for _, file := range index.files {
		index.link(file)
	}
	records := make([]EvidenceRecord, 0, len(index.records))
	for _, record := range index.records {
		records = append(records, record)
	}
	return records, sortDiagnostics(index.diagnostics), nil
}

func (index *semanticIndex) addPackage(pkg *packages.Package) {
	for _, item := range pkg.Errors {
		stage := "analysis"
		switch item.Kind {
		case packages.ListError:
			stage = "load"
		case packages.ParseError:
			stage = "parse"
		case packages.TypeError:
			stage = "typecheck"
		}
		path, line, column := diagnosticPosition(index.root, item.Pos)
		index.diagnostics = append(index.diagnostics, DiagnosticItem{
			Stage: stage, Package: &pkg.PkgPath, Path: path, Line: line, Column: column,
			Severity: "error", Message: redactRoot(index.root, item.Msg),
		})
	}
	if pkg.IllTyped && len(pkg.Errors) == 0 {
		index.problem(pkg.PkgPath, "", "typecheck", "package or dependency is ill-typed", 0)
	}
	if pkg.Fset == nil || pkg.Types == nil || pkg.TypesInfo == nil || len(pkg.Syntax) == 0 ||
		len(pkg.Syntax) != len(pkg.CompiledGoFiles) {
		index.problem(pkg.PkgPath, "", "load", "package has incomplete typed source", 0)
	}
	if pkg.Fset == nil {
		return
	}
	for _, tree := range pkg.Syntax {
		// Match each AST with its own token file. A failed parse can leave
		// Syntax shorter than CompiledGoFiles.
		filename := pkg.Fset.PositionFor(tree.Pos(), false).Filename
		path, err := normalizeRepoPath(filename, index.root)
		if err != nil {
			index.problem(pkg.PkgPath, "", "analysis", err.Error(), 0)
			continue
		}
		if strings.HasSuffix(path, "_test.go") {
			continue
		}
		if index.tracked != nil && !index.tracked[path] {
			index.problem(pkg.PkgPath, path, "analysis", "source is not tracked in the requested commit", 0)
			continue
		}
		resolved, err := filepath.EvalSymlinks(filename)
		if err != nil || filepath.Clean(resolved) != filepath.Clean(filename) {
			index.problem(pkg.PkgPath, path, "analysis", "cannot resolve source as a regular repository path", 0)
			continue
		}
		content, err := os.ReadFile(filename)
		if err != nil {
			index.problem(pkg.PkgPath, path, "analysis", "cannot read source bytes", 0)
			continue
		}
		index.packages[pkg.PkgPath] = index.packageID(pkg.PkgPath)
		index.files = append(index.files, sourceFile{pkg, tree, path, countTotalLines(content), computeArtifactHash(content)})
	}
}

func (file sourceFile) declarations(visit func(ast.Node, []*ast.Ident)) {
	for _, decl := range file.tree.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			visit(decl, []*ast.Ident{decl.Name})
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				switch spec := spec.(type) {
				case *ast.TypeSpec:
					visit(spec, []*ast.Ident{spec.Name})
				case *ast.ValueSpec:
					visit(spec, spec.Names)
				}
			}
		}
	}
}

func (index *semanticIndex) declare(file sourceFile, node ast.Node, names []*ast.Ident, ordinal *int) {
	pkg := file.pkg
	for _, name := range names {
		if name.Name == "_" {
			continue // Blank identifiers do not introduce a referable object.
		}
		if pkg.TypesInfo == nil || pkg.Types == nil {
			continue // addPackage already reported the missing typed data.
		}
		obj := pkg.TypesInfo.Defs[name]
		var id string
		var err error
		if f, ok := obj.(*types.Func); ok && f.Name() == "init" && f.Signature().Recv() == nil && f.Pkg() == pkg.Types {
			id = index.symbolID(f.Pkg().Path(), "function", "init#"+strconv.Itoa(*ordinal))
			*ordinal = *ordinal + 1
		} else if obj == nil || obj.Pkg() != pkg.Types {
			err = fmt.Errorf("declaration has no object in the loaded package")
		} else {
			id, err = index.symbolIDForObject(obj)
		}
		line := pkg.Fset.PositionFor(name.Pos(), false).Line
		if err != nil {
			index.problem(pkg.PkgPath, file.path, "analysis", fmt.Sprintf("%s: %v", name.Name, err), line)
			continue
		}
		if index.symbols[id] {
			index.problem(pkg.PkgPath, file.path, "analysis", "duplicate canonical symbol: "+id, line)
			continue
		}
		if !index.emit(file, node, "DECLARES", index.packages[pkg.PkgPath], id) {
			continue
		}
		index.emit(file, node, "DEFINED_IN", id, index.fileID(file.path))
		index.symbols[id] = true
		index.targets[canonicalObject(obj)] = id
		if len(names) == 1 {
			index.owners[node] = id
		}
	}
}

func (index *semanticIndex) link(file sourceFile) {
	pkg := file.pkg
	packageID := index.packages[pkg.PkgPath]
	for _, spec := range file.tree.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path == "" || !validIDText(path) {
			index.problem(pkg.PkgPath, file.path, "parse", "invalid import path", pkg.Fset.PositionFor(spec.Pos(), false).Line)
			continue
		}
		target := "package:" + path
		if imported := pkg.Imports[path]; imported != nil {
			if internalID := index.packages[imported.PkgPath]; internalID != "" {
				target = internalID
			}
		}
		index.emit(file, spec, "IMPORTS", packageID, target)
	}

	if pkg.TypesInfo == nil {
		return
	}
	file.declarations(func(node ast.Node, _ []*ast.Ident) {
		owner := index.owners[node]
		if owner == "" {
			owner = packageID
		}
		for child := range ast.Preorder(node) {
			ident, ok := child.(*ast.Ident)
			if !ok {
				continue
			}
			// go/types records selected methods in Uses at the selector
			// identifier as well as in Selections on the expression.
			obj := canonicalObject(pkg.TypesInfo.Uses[ident])
			if target := index.targets[obj]; target != "" {
				index.emit(file, ident, "REFERENCES", owner, target)
			}
		}
	})
}

func (index *semanticIndex) emit(file sourceFile, node ast.Node, relation, subject, object string) bool {
	fset := file.pkg.Fset
	// Ignore //line remappings. Evidence cites actual repository bytes.
	start := fset.PositionFor(node.Pos(), false).Line
	end := fset.PositionFor(node.End()-1, false).Line
	if start < 1 || end < start || end > file.lines {
		index.problem(file.pkg.PkgPath, file.path, "analysis", "invalid physical source range", start)
		return false
	}
	record := EvidenceRecord{
		RepoID: index.repoID, CommitSHA: index.commit, Path: file.path,
		StartLine: start, EndLine: end, SubjectID: subject, ObjectID: object, Relation: relation,
		AnalysisMethod: analysisMethod, EvidenceClass: evidenceClass, ArtifactHash: file.hash, SchemaVersion: schemaVersion,
	}
	record.EvidenceID = computeEvidenceID(record)
	index.records[record.EvidenceID] = record
	return true
}

func (index *semanticIndex) problem(pkg, path, stage, message string, line int) {
	item := DiagnosticItem{Stage: stage, Package: &pkg, Severity: "error", Message: message}
	if path != "" {
		item.Path = &path
	}
	if line > 0 {
		item.Line = &line
	}
	index.diagnostics = append(index.diagnostics, item)
}
