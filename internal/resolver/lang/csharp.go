package lang

import (
	"context"
	"slices"
	"strings"

	"github.com/roshankumar0036singh/gographctx/internal/graph"
	"github.com/roshankumar0036singh/gographctx/internal/parser"
	"github.com/roshankumar0036singh/gographctx/internal/resolver"
)

// CSharpResolver resolves calls against declarations in the workspace.
// An injected interface remains the target: a runtime container may choose
// a different implementation for each request.
type CSharpResolver struct{}

func NewCSharpResolver() *CSharpResolver { return &CSharpResolver{} }
func (*CSharpResolver) Language() string { return "csharp" }

type csIndex struct {
	bases      map[string][]string
	namespaces map[string]bool
	types      map[string]string
	extensions map[string][]parser.ParsedFunction
}

func csSymbols(rc *resolver.ResolutionContext) *csIndex {
	return rc.GetOrComputeCache("csharp.symbols", func() any {
		idx := &csIndex{map[string][]string{}, map[string]bool{}, map[string]string{}, map[string][]parser.ParsedFunction{}}
		for _, f := range rc.Files {
			if f.Language != "csharp" {
				continue
			}
			idx.namespaces[f.Package] = true
			for _, c := range f.Classes {
				// Do not expose nested classes under a top level short name.
				key := strings.ReplaceAll(c.QName, "::", ".")
				idx.types[key] = c.QName
			}
			for _, fn := range f.Functions {
				if len(fn.Params) > 0 && strings.HasPrefix(fn.Params[0].Type, "this ") {
					key := csName(f.Package, fn.Name)
					idx.extensions[key] = append(idx.extensions[key], fn)
				}
			}
		}
		for _, f := range rc.Files {
			if f.Language != "csharp" {
				continue
			}
			for _, c := range f.Classes {
				for _, base := range c.Bases {
					q := idx.csType(f, base)
					if q != "" {
						idx.bases[c.QName] = append(idx.bases[c.QName], q)
					}
				}
			}
		}
		return idx
	}).(*csIndex)
}

func csName(ns, name string) string {
	if ns == "" {
		return name
	}
	return ns + "." + name
}

func (*CSharpResolver) ResolveImports(ctx context.Context, f *parser.ParsedFile, rc *resolver.ResolutionContext) ([]resolver.ResolvedImport, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if f == nil {
		return nil, nil
	}
	if rc == nil {
		rc = &resolver.ResolutionContext{}
	}
	idx := csSymbols(rc)
	var out []resolver.ResolvedImport
	for _, imp := range f.Imports {
		ri := resolver.ResolvedImport{SourceFile: f.Path, ImportPath: imp.Path, Alias: imp.Alias, Line: imp.Line}
		if idx.namespaces[imp.Path] {
			ri.TargetPackage = imp.Path
		} else if idx.types[imp.Path] != "" {
			if i := strings.LastIndexByte(imp.Path, '.'); i >= 0 {
				ri.TargetPackage = imp.Path[:i]
			}
		} else {
			ri.IsExternal = true
		}
		out = append(out, ri)
	}
	return out, nil
}

func (*CSharpResolver) InferTypes(ctx context.Context, f *parser.ParsedFile, rc *resolver.ResolutionContext) (map[string]resolver.TypeInfo, error) {
	if f == nil {
		return nil, nil
	}
	if rc == nil {
		rc = &resolver.ResolutionContext{}
	}
	tm, err := resolver.InferTypes(ctx, f, rc)
	if err != nil {
		return nil, err
	}
	for _, c := range f.Classes {
		for _, field := range c.Fields {
			info := resolver.TypeInfo{Name: field.Type, Origin: resolver.OriginField, Confidence: 1}
			tm.Set(c.QName, field.Name, info)
			tm.Set(c.QName, "this."+field.Name, info)
		}
	}
	for _, fn := range f.Functions {
		for _, p := range fn.Params {
			tm.Set(fn.QName, p.Name, resolver.TypeInfo{Name: strings.TrimPrefix(p.Type, "this "), Origin: resolver.OriginParameter, Confidence: 1})
		}
	}
	return tm.ToFlatMap(), nil
}

// csType gives declarations in the current namespace precedence over imports.
// Two imported namespaces exposing the same short name are ambiguous.
func (idx *csIndex) csType(f *parser.ParsedFile, name string) string {
	name = strings.TrimSuffix(strings.TrimSpace(name), "?")
	if name == "" {
		return ""
	}
	first, rest, qualified := strings.Cut(name, ".")
	for _, u := range f.Imports {
		if u.Alias == first {
			if qualified {
				return idx.types[csName(u.Path, rest)]
			}
			return idx.types[u.Path]
		}
	}
	if q := idx.types[csName(f.Package, name)]; q != "" {
		return q
	}
	if qualified {
		return idx.types[name]
	}
	var result string
	for _, u := range f.Imports {
		if u.Alias != "" {
			continue
		}
		if q := idx.types[csName(u.Path, name)]; q != "" {
			if result != "" && result != q {
				return ""
			}
			result = q
		}
	}
	return result
}

// Only follow LINQ operations that preserve the element type. In particular
// Select can change it, so no inference is safe without the lambda's type.
func csReceiver(f *parser.ParsedFile, call parser.ParsedCall, types map[string]resolver.TypeInfo, idx *csIndex) string {
	recv := call.ReceiverName
	if recv == "" || recv == "this" {
		if i := strings.LastIndex(call.CallerQName, "::"); i >= 0 {
			return call.CallerQName[:i]
		}
		return ""
	}
	if t, ok := resolver.LookupFlat(types, call.CallerQName, recv); ok {
		return idx.csType(f, t.Name)
	}
	if !strings.Contains(recv, "(") {
		return idx.csType(f, recv)
	}
	parts := strings.Split(strings.TrimPrefix(recv, "this."), ".")
	t, ok := resolver.LookupFlat(types, call.CallerQName, parts[0])
	if !ok {
		return ""
	}
	seq := t.Name
	elem := ""
	if strings.HasSuffix(seq, "[]") {
		elem = strings.TrimSuffix(seq, "[]")
	} else if outer, inner, found := strings.Cut(seq, "<"); found && strings.HasSuffix(inner, ">") {
		switch outer {
		case "IEnumerable", "List", "IList", "IQueryable", "IReadOnlyList":
			elem = strings.TrimSuffix(inner, ">")
		}
	}
	if elem == "" {
		return ""
	}
	for i, step := range parts[1:] {
		method, _, ok := strings.Cut(step, "(")
		if !ok || !strings.HasSuffix(step, ")") {
			return ""
		}
		switch method {
		case "Where", "OrderBy", "OrderByDescending", "Skip", "Take", "Distinct":
			continue
		case "First", "FirstOrDefault", "Single", "SingleOrDefault", "Last", "LastOrDefault":
			if i == len(parts)-2 {
				return idx.csType(f, elem)
			}
		}
		return ""
	}
	return ""
}

func csAccepts(params []graph.Param, arity int) bool {
	for i, p := range params {
		if p.Variadic {
			return i == len(params)-1
		}
		if i >= arity && !p.Optional {
			return false
		}
	}
	return arity <= len(params)
}

// Search one inheritance level at a time so a nearer declaration wins.
func (idx *csIndex) inherited(rc *resolver.ResolutionContext, receiver, name string, arity int) []graph.Node {
	seen := map[string]bool{receiver: true}
	level := idx.bases[receiver]
	for len(level) > 0 {
		var next []string
		var matches []graph.Node
		for _, q := range level {
			if seen[q] {
				continue
			}
			seen[q] = true
			base, err := rc.View.GetUniqueByQName(q)
			if err != nil || base.Kind == graph.KindInterface {
				continue
			}
			matches = append(matches, csMethods(rc, q+"::"+name, arity)...)
			next = append(next, idx.bases[q]...)
		}
		if len(matches) > 0 {
			return matches
		}
		level = next
	}
	return nil
}

func csMethods(rc *resolver.ResolutionContext, q string, arity int) []graph.Node {
	var out []graph.Node
	for _, n := range rc.View.GetByQName(q) {
		if n.Language == "csharp" && n.Kind == graph.KindFunction && csAccepts(n.Params, arity) {
			out = append(out, n)
		}
	}
	return out
}

func (idx *csIndex) extensionsIn(rc *resolver.ResolutionContext, ns, receiver string, call parser.ParsedCall) []graph.Node {
	var out []graph.Node
	for _, fn := range idx.extensions[csName(ns, call.CalleeName)] {
		if !csAccepts(fn.Params, int(call.ArgumentCount)+1) {
			continue
		}
		for _, n := range csMethods(rc, fn.QName, int(call.ArgumentCount)+1) {
			decl := rc.LookupFile(n.File)
			if decl != nil && len(n.Params) > 0 && strings.HasPrefix(n.Params[0].Type, "this ") && idx.csType(decl, strings.TrimPrefix(n.Params[0].Type, "this ")) == receiver {
				out = append(out, n)
			}
		}
	}
	return out
}

func (*CSharpResolver) ResolveCalls(ctx context.Context, f *parser.ParsedFile, rc *resolver.ResolutionContext, imports []resolver.ResolvedImport, types map[string]resolver.TypeInfo) ([]resolver.ResolvedCall, []resolver.UnresolvedCall, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, nil, ctx.Err()
	}
	if f == nil {
		return nil, nil, nil
	}
	if rc == nil {
		rc = &resolver.ResolutionContext{}
	}
	idx := csSymbols(rc)
	var resolved []resolver.ResolvedCall
	var unresolved []resolver.UnresolvedCall
	for _, call := range f.Calls {
		if ctx != nil && ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		uid := ResolveCallerUIDForFile(rc, f, call.CallerQName, call.Line)
		key := resolver.BuildLookupKey(call.ReceiverName, f.Package, call.CalleeName)
		var candidates []graph.Node
		receiver := csReceiver(f, call, types, idx)
		tier := resolver.TierReceiverType
		methodLabel := "C# receiver " + receiver
		if rc.View != nil && call.IsConstructor {
			class := idx.csType(f, call.CalleeName)
			if class != "" {
				name := call.CalleeName[strings.LastIndexByte(call.CalleeName, '.')+1:]
				candidates = csMethods(rc, class+"::"+name, int(call.ArgumentCount))
				tier = resolver.TierQualifiedImport
				methodLabel = "C# constructor " + class
			}
		} else if rc.View != nil && !call.IsDynamic && receiver != "" {
			if call.ReceiverName == "" {
				candidates = csMethods(rc, call.CallerQName+"::"+call.CalleeName, int(call.ArgumentCount))
				if len(candidates) > 0 {
					tier = resolver.TierLocal
					methodLabel = "C# local function " + call.CalleeName
				}
			}
			if len(candidates) == 0 {
				if call.ReceiverName == "" || call.ReceiverName == "this" {
					tier = resolver.TierSelf
					methodLabel = "C# self " + receiver
				} else if _, hasLocal := resolver.LookupFlat(types, call.CallerQName, call.ReceiverName); !hasLocal && !strings.Contains(call.ReceiverName, "(") {
					tier = resolver.TierQualifiedImport
					methodLabel = "C# qualified " + receiver
				}
				candidates = csMethods(rc, receiver+"::"+call.CalleeName, int(call.ArgumentCount))
			}
			if len(candidates) == 0 {
				candidates = idx.inherited(rc, receiver, call.CalleeName, int(call.ArgumentCount))
			}
			if len(candidates) == 0 {
				tier = resolver.TierReceiverType
				methodLabel = "C# extension " + receiver
				candidates = idx.extensionsIn(rc, f.Package, receiver, call)
				if len(candidates) == 0 {
					for _, u := range imports {
						if !u.IsExternal && u.Alias == "" {
							candidates = append(candidates, idx.extensionsIn(rc, u.TargetPackage, receiver, call)...)
						}
					}
				}
			}
		}
		slices.SortFunc(candidates, func(a, b graph.Node) int { return strings.Compare(a.UID.String(), b.UID.String()) })
		candidates = slices.CompactFunc(candidates, func(a, b graph.Node) bool { return a.UID == b.UID })
		if len(candidates) == 1 {
			n := candidates[0]
			resolved = append(resolved, resolver.ResolvedCall{
				CallerUID:   uid,
				CallerQName: call.CallerQName,
				TargetUID:   n.UID,
				TargetQName: n.QName,
				Tier:        tier,
				EdgeKind:    graph.EdgeCalls,
				Line:        call.Line,
				Column:      uint16(call.Col),
				Method:      methodLabel,
				LookupKey:   key,
			})
			continue
		}
		u := resolver.UnresolvedCall{
			CallerUID:   uid,
			CallerQName: call.CallerQName,
			File:        f.Path,
			Line:        call.Line,
			Column:      uint16(call.Col),
			CalleeExpr:  csName(call.ReceiverName, call.CalleeName),
			LookupKey:   key,
			Status:      graph.CallStatusUnresolved,
			Tier:        resolver.TierUnresolved,
			Reason:      "no unique C# receiver or method",
		}
		if len(candidates) > 1 {
			u.Status = graph.CallStatusAmbiguous
			u.Reason = "ambiguous C# method overload"
			for _, n := range candidates {
				u.Candidates = append(u.Candidates, n.UID)
			}
		} else if isExternalCSharpCall(f, imports, idx, call, types) {
			u.Status = graph.CallStatusExternal
			u.Reason = "external C#/.NET symbol"
		}
		unresolved = append(unresolved, u)
	}
	return resolved, unresolved, nil
}

var externalCSTypes = map[string]bool{
	"System": true, "Math": true, "MathF": true, "Convert": true,
	"BitConverter": true, "BitOperations": true, "Encoding": true,
	"Unsafe": true, "MemoryMarshal": true, "Vector": true,
	"Vector64": true, "Vector128": true, "Vector256": true, "Vector512": true,
	"Span": true, "ReadOnlySpan": true, "Memory": true, "ReadOnlyMemory": true,
	"Array": true, "Buffer": true, "Enumerable": true, "Queryable": true,
	"String": true, "Char": true, "Object": true, "Type": true, "Activator": true,
	"GC": true, "Environment": true, "Interlocked": true, "Volatile": true,
	"Monitor": true, "Thread": true, "Task": true, "ValueTask": true,
	"CancellationToken": true, "Path": true, "File": true, "Directory": true,
	"Stream": true, "StreamReader": true, "StreamWriter": true,
	"TextReader": true, "TextWriter": true, "StringBuilder": true,
	"Console": true, "Debug": true, "Trace": true, "Stopwatch": true,
	"Guid": true, "DateTime": true, "TimeSpan": true, "Regex": true,
	"List": true, "Dictionary": true, "HashSet": true, "Queue": true, "Stack": true,
	"IEnumerable": true, "IList": true, "IDictionary": true, "ICollection": true, "IReadOnlyList": true,
	"ArgumentNullException": true, "ArgumentException": true, "ArgumentOutOfRangeException": true,
	"InvalidOperationException": true, "NotSupportedException": true, "NotImplementedException": true,
	"FormatException": true, "IOException": true, "ObjectDisposedException": true, "Exception": true,
	"string": true, "object": true, "bool": true, "char": true,
	"byte": true, "sbyte": true, "short": true, "ushort": true,
	"int": true, "uint": true, "long": true, "ulong": true,
	"float": true, "double": true, "decimal": true, "nint": true, "nuint": true,
}

func isExternalCSharpCall(f *parser.ParsedFile, imports []resolver.ResolvedImport, idx *csIndex, call parser.ParsedCall, types map[string]resolver.TypeInfo) bool {
	if call.IsDynamic {
		return false
	}
	target := call.ReceiverName
	if call.IsConstructor || target == "" {
		target = call.CalleeName
	}
	if !call.IsConstructor && call.ReceiverName == "" {
		return false
	}
	root := strings.TrimSpace(target)
	if dot := strings.IndexByte(root, '.'); dot >= 0 {
		root = root[:dot]
	}
	if generic := strings.IndexByte(root, '<'); generic >= 0 {
		root = root[:generic]
	}
	for _, u := range imports {
		if u.IsExternal && u.Alias != "" && u.Alias == root {
			return true
		}
	}
	if root != "" && idx.csType(f, root) == "" && externalCSTypes[root] {
		return true
	}
	if call.ReceiverName != "" {
		if t, ok := resolver.LookupFlat(types, call.CallerQName, call.ReceiverName); ok {
			base := strings.TrimSuffix(strings.TrimSpace(t.Name), "?")
			if before, _, cut := strings.Cut(base, "<"); cut {
				base = before
			}
			if idx.csType(f, base) == "" && (strings.HasSuffix(base, "[]") || externalCSTypes[base]) {
				return true
			}
		}
	}
	return false
}

// ResolveLinks uses the declared target kind, since C# uses the same syntax
// for base classes and implemented interfaces.
func (*CSharpResolver) ResolveLinks(ctx context.Context, f *parser.ParsedFile, rc *resolver.ResolutionContext, _ []resolver.ResolvedImport) ([]resolver.ResolvedLink, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if f == nil || rc == nil || rc.View == nil {
		return nil, nil
	}
	idx := csSymbols(rc)
	var links []resolver.ResolvedLink
	for _, c := range f.Classes {
		src, err := rc.View.GetUniqueByQName(c.QName)
		if err != nil {
			continue
		}
		for _, base := range c.Bases {
			q := idx.csType(f, base)
			if q == "" {
				continue
			}
			dst, err := rc.View.GetUniqueByQName(q)
			if err != nil || dst.Language != "csharp" {
				continue
			}
			kind := graph.EdgeInherits
			if dst.Kind == graph.KindInterface && c.Kind != graph.KindInterface {
				kind = graph.EdgeImplements
			}
			links = append(links, MakeResolvedLink(src.UID, c.QName, dst, kind, resolver.TierQualifiedImport, c.StartLine, "C# base "+base))
		}
	}
	return links, nil
}
