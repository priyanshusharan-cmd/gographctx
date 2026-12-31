package lang_test

import (
	"context"
	"errors"
	"testing"

	"github.com/roshankumar0036singh/gographctx/internal/graph"
	"github.com/roshankumar0036singh/gographctx/internal/parser/lang"
	"github.com/roshankumar0036singh/gographctx/internal/parser/treesitter"
)

func TestCSharpDeclarations(t *testing.T) {
	mgr, err := treesitter.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	p, err := lang.NewCSharpParser(mgr)
	if err != nil {
		t.Fatal(err)
	}
	source := []byte(`using Model = Project.Data;
namespace Project.Api;
public record Entry(int Id);
public interface ISink { void Save(Entry value); }
public class Handler : ISink {
    readonly ISink sink;
    public Handler(ISink sink) { this.sink = sink; }
    public string Label { get; set; }
    public void Save(Entry value) { sink.Save(value); }
}`)
	f, err := p.Parse(context.Background(), "Handler.cs", source)
	if err != nil {
		t.Fatal(err)
	}
	if f.HasSyntaxErrors || f.Package != "Project.Api" || len(f.Imports) != 1 || f.Imports[0].Path != "Project.Data" || f.Imports[0].Alias != "Model" {
		t.Fatalf("invalid header: %+v", f)
	}
	if len(f.Classes) != 3 || f.Classes[1].Kind != graph.KindInterface || len(f.Classes[0].Fields) != 1 || f.Classes[0].Fields[0].Name != "Id" {
		t.Fatalf("types: %+v", f.Classes)
	}
	c := f.Classes[2]
	if len(c.Fields) != 2 || c.Fields[1].Name != "Label" || c.Fields[1].Type != "string" || len(c.Bases) != 1 || c.Bases[0] != "ISink" {
		t.Fatalf("handler: %+v", c)
	}
	if len(f.Functions) != 5 || !f.Functions[1].IsConstructor || len(f.Calls) != 1 || f.Calls[0].CallerQName != "Project.Api::Handler::Save" || f.Calls[0].ArgumentCount != 1 {
		t.Fatalf("functions: %+v calls: %+v", f.Functions, f.Calls)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = p.Parse(ctx, "Handler.cs", source); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
}

func TestCSharpCallersAndParameters(t *testing.T) {
	mgr, err := treesitter.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	p, err := lang.NewCSharpParser(mgr)
	if err != nil {
		t.Fatal(err)
	}
	f, err := p.Parse(context.Background(), "C.cs", []byte(`class C {
 int Value {get {return Read();} init {Write(value);}}
 int this[int i] {get {return Read();}}
 public static C operator +(C a,C b) => Add(a,b);
 void Run(int n=1, params string[] names) {void Local(){Log();} Local();}
 }`))
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"C::get_Value": true, "C::init_Value": true, "C::get_Item": true, "C::operator +": true, "C::Run::Local": true, "C::Run": true}
	for _, call := range f.Calls {
		delete(want, call.CallerQName)
	}
	for _, fn := range f.Functions {
		if fn.Name == "" {
			t.Fatal("empty member")
		}
		if fn.Name == "Run" && (len(fn.Params) != 2 || !fn.Params[0].Optional || !fn.Params[1].Variadic) {
			t.Errorf("params %+v", fn.Params)
		}
	}
	if len(want) > 0 {
		t.Errorf("missing %v", want)
	}
}

func TestCSharpRecoveredNames(t *testing.T) {
	mgr, err := treesitter.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	p, err := lang.NewCSharpParser(mgr)
	if err != nil {
		t.Fatal(err)
	}
	f, err := p.Parse(context.Background(), "Recovered.cs", []byte(`namespace N {
 class C { void Print(string[] types) {
#if DEBUG
 Log($"value {types[0]}");
#else
 Log("other");
#endif
 } }
 }`))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range f.Classes {
		if c.Name == "" {
			t.Fatal("empty class")
		}
	}
	for _, fn := range f.Functions {
		if fn.Name == "" {
			t.Fatal("empty member")
		}
	}
}

func TestCSharpSkipsNameofCalls(t *testing.T) {
	mgr, err := treesitter.NewManager()
	if err != nil {
		t.Fatal(err)
	}
	defer mgr.Close()
	p, err := lang.NewCSharpParser(mgr)
	if err != nil {
		t.Fatal(err)
	}
	f, err := p.Parse(context.Background(), "Nameof.cs", []byte(`class Guard {
 void Check(string value) {
  var label = nameof(value);
  Log(label);
 }
 void Log(string msg) {}
}`))
	if err != nil {
		t.Fatal(err)
	}
	for _, call := range f.Calls {
		if call.CalleeName == "nameof" {
			t.Fatalf("nameof(...) should not be recorded as a call: %+v", call)
		}
	}
	if len(f.Calls) != 1 || f.Calls[0].CalleeName != "Log" {
		t.Fatalf("expected only Log call, got %+v", f.Calls)
	}
}
