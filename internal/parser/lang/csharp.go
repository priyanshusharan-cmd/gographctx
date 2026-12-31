package lang

import (
	"context"
	"fmt"

	"strings"

	"github.com/odvcencio/gotreesitter"
	"github.com/roshankumar0036singh/gographctx/internal/graph"
	"github.com/roshankumar0036singh/gographctx/internal/parser"
	"github.com/roshankumar0036singh/gographctx/internal/parser/treesitter"
)

// CSharpParser extracts declarations and call sites from C# source.
type CSharpParser struct {
	mgr *treesitter.Manager
}

// NewCSharpParser constructs a CSharp LanguageParser backed by mgr.
func NewCSharpParser(mgr *treesitter.Manager) (*CSharpParser, error) {
	if mgr == nil {
		return nil, ErrNilTreeSitterManager
	}
	return &CSharpParser{mgr: mgr}, nil
}

// Language returns the canonical language name ("csharp").
func (p *CSharpParser) Language() string {
	return treesitter.LangCSharp
}

// Extensions returns the file extensions handled by CSharpParser ([".cs"]).
func (p *CSharpParser) Extensions() []string {
	return treesitter.ExtensionsForLanguage(treesitter.LangCSharp)
}

// Parse parses a CSharp source file in a single AST pass and returns a ParsedFile.
func (p *CSharpParser) Parse(ctx context.Context, path string, source []byte) (*parser.ParsedFile, error) {
	if p == nil || p.mgr == nil {
		return nil, ErrNilTreeSitterManager
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	pt, err := p.mgr.ParseContext(ctx, treesitter.LangCSharp, source)
	if err != nil {
		return nil, err
	}
	defer pt.Release()

	root := pt.RootNode()
	lang := pt.Grammar

	out := &parser.ParsedFile{
		Path:        path,
		Language:    treesitter.LangCSharp,
		ContentHash: ComputeContentHash(source),
		LineCount:   CountLines(source),
	}
	if root == nil {
		return out, nil
	}

	if pt.HasError() {
		out.HasSyntaxErrors = true
		out.ParseErrors = CollectSyntaxErrors(root, lang, maxCollectedSyntaxErrors)
	}

	e := csExtractor{pt: pt, out: out}
	e.walk(root, "", -1, "")
	return out, nil
}

// RegisterCSharp creates a CSharpParser backed by mgr and registers it into reg.
func RegisterCSharp(reg *parser.Registry, mgr *treesitter.Manager) (*CSharpParser, error) {
	if reg == nil {
		return nil, fmt.Errorf("%w: nil registry", parser.ErrInvalidParser)
	}
	cp, err := NewCSharpParser(mgr)
	if err != nil {
		return nil, err
	}
	if err := reg.Register(cp); err != nil {
		return nil, err
	}
	return cp, nil
}

type csExtractor struct {
	pt  *treesitter.ParsedTree
	out *parser.ParsedFile
}

func (e *csExtractor) field(n *gotreesitter.Node, key string) string {
	if n == nil {
		return ""
	}
	return e.pt.NodeText(n.ChildByFieldName(key, e.pt.Grammar))
}

func csQualified(scope, name string) string {
	if scope == "" {
		return name
	}
	return scope + "::" + name
}

func (e *csExtractor) params(n *gotreesitter.Node) []graph.Param {
	var params []graph.Param
	if n == nil {
		return nil
	}
	for i := 0; i < n.ChildCount(); i++ {
		p := n.Child(i)
		// The grammar places the params array directly under parameter_list.
		if p.Type(e.pt.Grammar) == "params" {
			if name := e.field(n, "name"); name != "" {
				params = append(params, graph.Param{Name: name, Type: e.field(n, "type"), Variadic: true})
			}
			break
		}
		if p.Type(e.pt.Grammar) != "parameter" {
			continue
		}
		typ := e.field(p, "type")
		if strings.HasPrefix(e.pt.NodeText(p), "this ") {
			typ = "this " + typ
		}
		param := graph.Param{Name: e.declName(p), Type: typ}
		for j := 0; j < p.ChildCount(); j++ {
			switch p.Child(j).Type(e.pt.Grammar) {
			case "=":
				param.Optional = true
			case "params":
				param.Variadic = true
			}
		}
		if param.Name != "" {
			params = append(params, param)
		}
	}
	return params
}

// Field mappings can be missing after recovery around directives or interpolation.
func (e *csExtractor) declName(n *gotreesitter.Node) string {
	if name := strings.TrimSpace(e.field(n, "name")); name != "" {
		return name
	}
	for i := n.NamedChildCount() - 1; i >= 0; i-- {
		child := n.NamedChild(i)
		if child.Type(e.pt.Grammar) == "identifier" && child != n.ChildByFieldName("type", e.pt.Grammar) && child != n.ChildByFieldName("returns", e.pt.Grammar) {
			return strings.TrimSpace(e.pt.NodeText(child))
		}
	}
	return ""
}

// Keep the enclosing class index rather than a pointer into the growing slice.
func (e *csExtractor) walk(n *gotreesitter.Node, ns string, owner int, caller string) {
	lang := e.pt.Grammar
	kind := n.Type(lang)
	name := e.field(n, "name")
	switch kind {
	case "class_declaration", "struct_declaration", "interface_declaration", "record_declaration", "property_declaration", "method_declaration", "constructor_declaration", "local_function_statement":
		name = e.declName(n)
		if name == "" {
			return
		}
	case "indexer_declaration":
		name = "Item"
	case "operator_declaration":
		op := e.field(n, "operator")
		if op == "" {
			return
		}
		name = "operator " + op
	case "accessor_declaration":
		if caller == "" || name == "" {
			return
		}
		name = name + "_" + caller
	}
	start, end := NodeStartLine(n), NodeEndLine(n)
	switch kind {
	case "using_directive":
		if count := n.NamedChildCount(); count > 0 {
			e.out.Imports = append(e.out.Imports, parser.ParsedImport{Path: e.pt.NodeText(n.NamedChild(count - 1)), Alias: name, Line: start})
		}
		return
	case "namespace_declaration":
		if ns != "" {
			ns += "."
		}
		ns += name
		if e.out.Package == "" {
			e.out.Package = ns
		}
	case "class_declaration", "struct_declaration", "interface_declaration", "record_declaration":
		scope := ns
		if owner >= 0 {
			scope = e.out.Classes[owner].QName
		}
		cls := parser.ParsedClass{Name: name, QName: csQualified(scope, name), Kind: graph.KindClass, StartLine: start, EndLine: end}
		if kind == "interface_declaration" {
			cls.Kind = graph.KindInterface
		}
		if kind == "struct_declaration" {
			cls.Kind = graph.KindStruct
		}
		for i := 0; i < n.NamedChildCount(); i++ {
			child := n.NamedChild(i)
			switch child.Type(lang) {
			case "base_list":
				for j := 0; j < child.NamedChildCount(); j++ {
					base := child.NamedChild(j)
					if base.Type(lang) != "comment" {
						cls.Bases = append(cls.Bases, e.pt.NodeText(base))
					}
				}
			case "parameter_list":
				for _, param := range e.params(child) {
					cls.Fields = append(cls.Fields, parser.ParsedField{Name: param.Name, QName: csQualified(cls.QName, param.Name), Type: param.Type, StartLine: start})
				}
			}
		}
		owner = len(e.out.Classes)
		e.out.Classes = append(e.out.Classes, cls)
		caller = ""
	case "property_declaration", "indexer_declaration":
		for i := 0; i < n.NamedChildCount(); i++ {
			child := n.NamedChild(i)
			if child.Type(lang) == "accessor_list" {
				e.walk(child, ns, owner, name)
			}
		}
		if kind == "indexer_declaration" {
			return
		}
		if owner >= 0 {
			c := &e.out.Classes[owner]
			c.Fields = append(c.Fields, parser.ParsedField{Name: name, QName: csQualified(c.QName, name), Type: e.field(n, "type"), StartLine: start, EndLine: end})
		}
		return
	case "variable_declaration":
		typ := e.field(n, "type")
		for i := 0; i < n.NamedChildCount(); i++ {
			v := n.NamedChild(i)
			if v.Type(lang) != "variable_declarator" {
				continue
			}
			id := e.declName(v)
			if id == "" {
				continue
			}
			if caller != "" {
				local := parser.ParsedLocalVar{Name: id, ScopeQName: caller, ExplicitType: typ, Line: NodeStartLine(v)}
				if typ == "var" {
					local.ExplicitType = ""
					if v.NamedChildCount() > 1 && v.NamedChild(1).Type(lang) == "object_creation_expression" {
						local.ExplicitType = e.field(v.NamedChild(1), "type")
					}
				}
				e.out.LocalVars = append(e.out.LocalVars, local)
			} else if owner >= 0 {
				c := &e.out.Classes[owner]
				c.Fields = append(c.Fields, parser.ParsedField{Name: id, QName: csQualified(c.QName, id), Type: typ, StartLine: start, EndLine: end})
			}
		}
	case "method_declaration", "constructor_declaration", "accessor_declaration", "operator_declaration", "local_function_statement":
		if owner < 0 {
			return
		}
		c := e.out.Classes[owner]
		scope := c.QName
		if kind == "local_function_statement" && caller != "" {
			scope = caller
		}
		caller = csQualified(scope, name)
		e.out.Functions = append(e.out.Functions, parser.ParsedFunction{
			Name:          name,
			QName:         caller,
			Kind:          graph.KindFunction,
			ReceiverType:  c.Name,
			IsMethod:      true,
			IsConstructor: kind == "constructor_declaration",
			StartLine:     start,
			EndLine:       end,
			Params:        e.params(n.ChildByFieldName("parameters", lang)),
			ReturnType:    e.field(n, "returns"),
		})
	case "invocation_expression", "object_creation_expression":
		if caller != "" {
			call := parser.ParsedCall{CallerQName: caller, Line: start, Col: NodeStartCol(n), IsConstructor: kind == "object_creation_expression"}
			if call.IsConstructor {
				call.CalleeName = e.field(n, "type")
			} else if fn := n.ChildByFieldName("function", lang); fn != nil {
				call.ReceiverName = e.receiver(fn.ChildByFieldName("expression", lang))
				call.IsMethodCall = call.ReceiverName != ""
				call.CalleeName = e.field(fn, "name")
				if call.CalleeName == "" {
					call.CalleeName = e.pt.NodeText(fn)
				}
				call.CalleeName, _, _ = strings.Cut(call.CalleeName, "<")
			}
			if args := n.ChildByFieldName("arguments", lang); args != nil {
				for i := 0; i < args.NamedChildCount(); i++ {
					if args.NamedChild(i).Type(lang) == "argument" {
						call.ArgumentCount++
					}
				}
			}
			if !call.IsConstructor && call.ReceiverName == "" && call.CalleeName == "nameof" {
				return
			}
			if call.CalleeName != "" {
				e.out.Calls = append(e.out.Calls, call)
			}
		}
	}
	for i := 0; i < n.NamedChildCount(); i++ {
		child := n.NamedChild(i)
		if child.Type(lang) == "file_scoped_namespace_declaration" {
			ns = e.field(child, "name")
			e.out.Package = ns
			continue
		}
		e.walk(child, ns, owner, caller)
	}
}

// Normalize chained invocations using the syntax tree. A dot inside a LINQ
// predicate (e.g. x.Id) is not a separator in the receiver chain.
func (e *csExtractor) receiver(n *gotreesitter.Node) string {
	if n == nil {
		return ""
	}
	lang := e.pt.Grammar
	if n.Type(lang) == "invocation_expression" {
		fn := n.ChildByFieldName("function", lang)
		if fn != nil && fn.Type(lang) == "member_access_expression" {
			return e.receiver(fn.ChildByFieldName("expression", lang)) + "." + e.field(fn, "name") + "()"
		}
	}
	return e.pt.NodeText(n)
}
