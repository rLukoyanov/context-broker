//go:build cgo

package tsindex

import (
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	tree_sitter "github.com/tree-sitter/go-tree-sitter"
	tree_sitter_go "github.com/tree-sitter/tree-sitter-go/bindings/go"
	tree_sitter_java "github.com/tree-sitter/tree-sitter-java/bindings/go"
	tree_sitter_javascript "github.com/tree-sitter/tree-sitter-javascript/bindings/go"
	tree_sitter_python "github.com/tree-sitter/tree-sitter-python/bindings/go"
	tree_sitter_typescript "github.com/tree-sitter/tree-sitter-typescript/bindings/go"
)

const backendAvailable = true

func languageForExt(ext string) (family, key string, lang *tree_sitter.Language, ok bool) {
	switch ext {
	case ".go":
		return "go", "go", tree_sitter.NewLanguage(tree_sitter_go.Language()), true
	case ".py":
		return "python", "python", tree_sitter.NewLanguage(tree_sitter_python.Language()), true
	case ".js", ".jsx", ".mjs", ".cjs":
		return "js", "js", tree_sitter.NewLanguage(tree_sitter_javascript.Language()), true
	case ".ts":
		return "js", "ts", tree_sitter.NewLanguage(tree_sitter_typescript.LanguageTypescript()), true
	case ".tsx":
		return "js", "tsx", tree_sitter.NewLanguage(tree_sitter_typescript.LanguageTSX()), true
	case ".java":
		return "java", "java", tree_sitter.NewLanguage(tree_sitter_java.Language()), true
	}
	return "", "", nil, false
}

// Analyze parses all supported files with tree-sitter and extracts definitions
// and reference candidates. Parse errors are tolerated: tree-sitter recovers
// and still yields a usable tree.
func Analyze(files []File) Result {
	out := Result{Available: true, Files: map[string]FileResult{}}
	parsers := map[string]*tree_sitter.Parser{}
	defer func() {
		for _, p := range parsers {
			p.Close()
		}
	}()

	for _, f := range files {
		family, key, lang, ok := languageForExt(f.Ext)
		if !ok {
			continue
		}
		parser := parsers[key]
		if parser == nil {
			parser = tree_sitter.NewParser()
			if err := parser.SetLanguage(lang); err != nil {
				parser.Close()
				continue
			}
			parsers[key] = parser
		}
		tree := parser.Parse([]byte(f.Content), nil)
		if tree == nil {
			continue
		}
		root := tree.RootNode()
		if root == nil {
			tree.Close()
			continue
		}
		res := extractFile(family, root, []byte(f.Content))
		tree.Close()
		if len(res.Definitions) == 0 && len(res.References) == 0 {
			continue
		}
		out.Files[f.Rel] = res
		out.Symbols += len(res.Definitions)
	}
	return out
}

type extractor struct {
	family string
	src    []byte
	defs   map[string]Definition
	refs   map[string]int
}

func extractFile(family string, root *tree_sitter.Node, src []byte) FileResult {
	e := &extractor{
		family: family,
		src:    src,
		defs:   map[string]Definition{},
		refs:   map[string]int{},
	}
	e.walk(root)

	defs := make([]Definition, 0, len(e.defs))
	for _, d := range e.defs {
		defs = append(defs, d)
	}
	sort.Slice(defs, func(i, j int) bool { return defs[i].Name < defs[j].Name })
	return FileResult{Language: family, Definitions: defs, References: e.refs}
}

func (e *extractor) walk(n *tree_sitter.Node) {
	if n == nil {
		return
	}
	kind := n.Kind()
	e.record(n, kind)
	count := n.NamedChildCount()
	for i := uint(0); i < count; i++ {
		e.walk(n.NamedChild(i))
	}
}

func (e *extractor) record(n *tree_sitter.Node, kind string) {
	switch e.family {
	case "go":
		e.recordGo(n, kind)
	case "python":
		e.recordPython(n, kind)
	case "js":
		e.recordJS(n, kind)
	case "java":
		e.recordJava(n, kind)
	}
}

func (e *extractor) text(n *tree_sitter.Node) string {
	if n == nil {
		return ""
	}
	return strings.TrimSpace(n.Utf8Text(e.src))
}

func (e *extractor) fieldText(n *tree_sitter.Node, field string) string {
	if n == nil {
		return ""
	}
	return e.text(n.ChildByFieldName(field))
}

func (e *extractor) addDef(name string, exported bool) {
	name = strings.TrimSpace(name)
	if !validSymbolName(name) {
		return
	}
	if old, ok := e.defs[name]; ok {
		if exported && !old.Exported {
			old.Exported = true
			e.defs[name] = old
		}
		return
	}
	e.defs[name] = Definition{Name: name, Exported: exported}
}

func (e *extractor) addRef(name string) {
	name = strings.TrimSpace(name)
	if !validSymbolName(name) {
		return
	}
	if e.refs[name] < 1000 {
		e.refs[name]++
	}
}

func validSymbolName(name string) bool {
	if utf8.RuneCountInString(name) < 3 {
		return false
	}
	for i, r := range name {
		if i == 0 {
			if !unicode.IsLetter(r) && r != '_' && r != '$' {
				return false
			}
			continue
		}
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '_' && r != '$' {
			return false
		}
	}
	return true
}

func goExported(name string) bool {
	r, _ := utf8.DecodeRuneInString(name)
	return unicode.IsUpper(r)
}

// ---------- Go ----------

func (e *extractor) recordGo(n *tree_sitter.Node, kind string) {
	switch kind {
	case "function_declaration", "method_declaration":
		name := e.fieldText(n, "name")
		e.addDef(name, goExported(name))
	case "type_spec", "type_alias":
		if !isGoTopLevelDecl(n, "type_declaration") {
			return
		}
		name := e.fieldText(n, "name")
		e.addDef(name, goExported(name))
	case "var_spec", "const_spec":
		parentKind := ""
		if p := n.Parent(); p != nil {
			parentKind = p.Kind()
		}
		if parentKind != "var_declaration" && parentKind != "const_declaration" {
			return
		}
		if !isGoTopLevelDecl(n, parentKind) {
			return
		}
		name := e.fieldText(n, "name")
		e.addDef(name, goExported(name))
	case "call_expression":
		e.recordCallTarget(n.ChildByFieldName("function"))
	}
}

// isGoTopLevelDecl reports whether n's parent has parentKind and that parent's
// parent is the file root (package-level declaration, not a local one).
func isGoTopLevelDecl(n *tree_sitter.Node, parentKind string) bool {
	p := n.Parent()
	if p == nil || p.Kind() != parentKind {
		return false
	}
	gp := p.Parent()
	return gp != nil && gp.Kind() == "source_file"
}

func (e *extractor) recordCallTarget(fn *tree_sitter.Node) {
	if fn == nil {
		return
	}
	switch fn.Kind() {
	case "identifier", "type_identifier":
		e.addRef(e.text(fn))
	case "selector_expression":
		field := fn.ChildByFieldName("field")
		if field != nil && (field.Kind() == "field_identifier" || field.Kind() == "identifier") {
			e.addRef(e.text(field))
		}
	case "member_expression":
		prop := fn.ChildByFieldName("property")
		if prop != nil && (prop.Kind() == "property_identifier" || prop.Kind() == "identifier") {
			e.addRef(e.text(prop))
		}
	}
}

// ---------- Python ----------

func (e *extractor) recordPython(n *tree_sitter.Node, kind string) {
	switch kind {
	case "function_definition", "class_definition":
		name := e.fieldText(n, "name")
		if strings.HasPrefix(name, "__") && strings.HasSuffix(name, "__") {
			return
		}
		e.addDef(name, !strings.HasPrefix(name, "_"))
	case "call":
		fn := n.ChildByFieldName("function")
		if fn == nil {
			return
		}
		switch fn.Kind() {
		case "identifier":
			e.addRef(e.text(fn))
		case "attribute":
			attr := fn.ChildByFieldName("attribute")
			if attr != nil {
				e.addRef(e.text(attr))
			}
		}
	}
}

// ---------- JavaScript / TypeScript / TSX ----------

func (e *extractor) recordJS(n *tree_sitter.Node, kind string) {
	switch kind {
	case "function_declaration", "class_declaration",
		"interface_declaration", "type_alias_declaration", "enum_declaration",
		"abstract_class_declaration":
		e.addDef(e.fieldText(n, "name"), e.nodeExported(n))
	case "method_definition":
		// Object literal methods (`{ log() {} }`) also use method_definition;
		// only class methods are real cross-file definition candidates.
		if p := n.Parent(); p == nil || p.Kind() != "class_body" {
			return
		}
		e.addDef(e.fieldText(n, "name"), e.nodeExported(n))
	case "variable_declarator":
		if !isTopLevelJSVariable(n) {
			return
		}
		value := n.ChildByFieldName("value")
		if value == nil {
			return
		}
		switch value.Kind() {
		case "arrow_function", "function_expression", "class":
			e.addDef(e.fieldText(n, "name"), e.nodeExported(n))
		}
	case "call_expression":
		fn := n.ChildByFieldName("function")
		if fn == nil {
			return
		}
		switch fn.Kind() {
		case "identifier":
			e.addRef(e.text(fn))
		case "member_expression":
			prop := fn.ChildByFieldName("property")
			if prop != nil {
				e.addRef(e.text(prop))
			}
		}
	case "new_expression":
		ctor := n.ChildByFieldName("constructor")
		if ctor == nil {
			return
		}
		switch ctor.Kind() {
		case "identifier", "type_identifier":
			e.addRef(e.text(ctor))
		case "member_expression":
			prop := ctor.ChildByFieldName("property")
			if prop != nil {
				e.addRef(e.text(prop))
			}
		}
	case "jsx_opening_element", "jsx_self_closing_element":
		name := n.ChildByFieldName("name")
		if name != nil && (name.Kind() == "identifier" || name.Kind() == "type_identifier") {
			e.addRef(e.text(name))
		}
	}
}

func (e *extractor) nodeExported(n *tree_sitter.Node) bool {
	p := n.Parent()
	for depth := 0; p != nil && depth < 8; depth++ {
		switch p.Kind() {
		case "export_statement":
			return true
		case "program", "statement_block", "function_declaration", "function_expression",
			"arrow_function", "method_definition":
			return false
		}
		p = p.Parent()
	}
	return false
}

func isTopLevelJSVariable(n *tree_sitter.Node) bool {
	p := n.Parent()
	if p == nil {
		return false
	}
	switch p.Kind() {
	case "lexical_declaration", "variable_declaration":
	default:
		return false
	}
	gp := p.Parent()
	if gp == nil {
		return false
	}
	return gp.Kind() == "program" || gp.Kind() == "export_statement"
}

// ---------- Java ----------

func (e *extractor) recordJava(n *tree_sitter.Node, kind string) {
	switch kind {
	case "class_declaration", "interface_declaration", "enum_declaration",
		"record_declaration", "annotation_type_declaration", "method_declaration",
		"constructor_declaration":
		e.addDef(e.fieldText(n, "name"), e.hasPublicModifier(n))
	case "method_invocation":
		if name := n.ChildByFieldName("name"); name != nil {
			e.addRef(e.text(name))
		}
	case "object_creation_expression":
		e.addJavaTypeRef(n.ChildByFieldName("type"))
	case "type_identifier":
		// Type usages such as fields, parameters, casts and extends/implements.
		// Same-file definitions are ignored by the linker, undefined externals
		// (JDK types) produce no edges.
		e.addRef(e.text(n))
	}
}

func (e *extractor) addJavaTypeRef(n *tree_sitter.Node) {
	if n == nil {
		return
	}
	switch n.Kind() {
	case "type_identifier":
		e.addRef(e.text(n))
	case "generic_type":
		for i := uint(0); i < n.NamedChildCount(); i++ {
			child := n.NamedChild(i)
			if child != nil && (child.Kind() == "type_identifier" || child.Kind() == "scoped_type_identifier") {
				e.addJavaTypeRef(child)
				return
			}
		}
	case "scoped_type_identifier":
		for i := n.NamedChildCount(); i > 0; i-- {
			child := n.NamedChild(i - 1)
			if child != nil && child.Kind() == "type_identifier" {
				e.addRef(e.text(child))
				return
			}
		}
	}
}

func (e *extractor) hasPublicModifier(n *tree_sitter.Node) bool {
	count := n.NamedChildCount()
	for i := uint(0); i < count; i++ {
		child := n.NamedChild(i)
		if child == nil || child.Kind() != "modifiers" {
			continue
		}
		for _, word := range strings.Fields(child.Utf8Text(e.src)) {
			if word == "public" {
				return true
			}
		}
	}
	return false
}
