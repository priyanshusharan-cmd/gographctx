package pipeline_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/roshankumar0036singh/gographctx/internal/config"
	"github.com/roshankumar0036singh/gographctx/internal/graph"
	"github.com/roshankumar0036singh/gographctx/internal/pipeline"
	"github.com/roshankumar0036singh/gographctx/internal/storage"
)

func TestCSharpCrossFileResolution(t *testing.T) {
	root := t.TempDir()
	for path, source := range map[string]string{
		"Model.cs": `namespace Domain {
 public interface IStore { void Save(); }
 public class Store : IStore { public void Save() {} }
 public record Order(int Id) { public void Ship() {} }
 public class Base { public void Inherited() {} }
 public class A { public void Ping() {} }
 public class Job {
  public Job(int id) {}
  public void Start() {}
 }
 public static class Audit { public static void Log() {} }
}`,
		"Extensions.cs": `using Domain;
namespace Tools;
public static class Extensions {
 public static void Archive(this Order item) {}
}`,
		"Conflicts.cs": `namespace Other { public class A { public void Ping() {} } }`,
		"Handler.cs": `using Domain;
using Tools;
using Other;
using Logger = Domain.Audit;
using System.Linq;
using System.Collections.Generic;
namespace App;
public class Handler : Base {
 private readonly IStore store;
 public Handler(IStore injected) { store = injected; }
 public void Run(List<Order> orders, Order item) {
  this.store.Save();
  orders.Where(x => x.Id > 0).First().Ship();
  item.Archive();
  Logger.Log();
  Helper();
  Inherited();
  Many(1,2,3);
  void Local() {}
  Local();
  var job = new Job(42);
  job.Start();
 }
 void Helper(int count=1) {}
 void Many(params int[] values) {}
 void Unknown(List<Order> orders, dynamic other, A ambiguous) {
  orders.Select(x => x.Id).First().Ship();
  other.Save();
  ambiguous.Ping();
 }
}`,
	} {
		if err := os.WriteFile(filepath.Join(root, path), []byte(source), 0600); err != nil {
			t.Fatal(err)
		}
	}
	res, err := pipeline.IndexRepository(context.Background(), root, config.DefaultConfig(), pipeline.IndexOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	res.Graph.View(func(v *graph.ReadView) {
		node := func(q string) graph.UID {
			n, e := v.GetUniqueByQName(q)
			if e != nil {
				t.Fatalf("%s: %v", q, e)
			}
			return n.UID
		}
		run := node("App::Handler::Run")
		wantTiers := map[string]graph.ResolutionTier{
			"Domain::IStore::Save":       graph.TierReceiverType,
			"Domain::Order::Ship":        graph.TierReceiverType,
			"Tools::Extensions::Archive": graph.TierReceiverType,
			"Domain::Audit::Log":         graph.TierQualifiedImport,
			"Domain::Job::Job":           graph.TierQualifiedImport,
			"Domain::Job::Start":         graph.TierReceiverType,
			"App::Handler::Helper":       graph.TierSelf,
			"Domain::Base::Inherited":    graph.TierSelf,
			"App::Handler::Many":         graph.TierSelf,
			"App::Handler::Run::Local":   graph.TierLocal,
		}
		for target, wantTier := range wantTiers {
			edge, ok := v.GetEdge(run, node(target), graph.EdgeCalls)
			if !ok {
				t.Errorf("missing call to %s", target)
			} else if edge.Tier != wantTier {
				t.Errorf("%s tier = %v, want %v", target, edge.Tier, wantTier)
			}
		}
		if v.HasEdge(run, node("Domain::Store::Save"), graph.EdgeCalls) {
			t.Error("guessed a runtime implementation")
		}
		if len(v.GetCallees(node("App::Handler::Unknown"))) != 0 {
			t.Error("resolved a dynamic or projected receiver")
		}
		if !v.HasEdge(node("Domain::Store"), node("Domain::IStore"), graph.EdgeImplements) {
			t.Error("missing implementation")
		}
		if !v.HasEdge(node("App::Handler"), node("Domain::Base"), graph.EdgeInherits) {
			t.Error("missing inheritance")
		}
	})

	// Verify snapshot reload preserves Optional/Variadic flags needed by csAccepts.
	store, loaded, _, err := storage.LoadStore(
		res.StoreDir,
		storage.WriteOptions{Compress: true},
		storage.WALOptions{},
		storage.LoadOptions{AllowTrailingPartialWAL: true},
	)
	if err != nil {
		t.Fatalf("LoadStore: %v", err)
	}
	defer func() { _ = store.Close() }()
	loaded.View(func(v *graph.ReadView) {
		helper, err := v.GetUniqueByQName("App::Handler::Helper")
		if err != nil || len(helper.Params) != 1 || !helper.Params[0].Optional {
			t.Fatalf("reloaded Helper lost Optional flag: %+v (err=%v)", helper.Params, err)
		}
		many, err := v.GetUniqueByQName("App::Handler::Many")
		if err != nil || len(many.Params) != 1 || !many.Params[0].Variadic {
			t.Fatalf("reloaded Many lost Variadic flag: %+v (err=%v)", many.Params, err)
		}
	})
}

func TestCSharpDiagnosticsExternalAndAmbiguous(t *testing.T) {
	root := t.TempDir()
	src := `using System;
namespace App;
public class Worker {
 public void Over(int a) {}
 public void Over(string a) {}
 public void Run(string text) {
  Console.WriteLine(text);
  _ = text.Trim();
  Over(1);
 }
}
`
	if err := os.WriteFile(filepath.Join(root, "Worker.cs"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	res, err := pipeline.IndexRepository(context.Background(), root, config.DefaultConfig(), pipeline.IndexOptions{Force: true})
	if err != nil {
		t.Fatal(err)
	}
	var extCount, ambigCount int
	var sawAmbigReason bool
	for _, cs := range res.Graph.GetCallSites() {
		switch cs.Status {
		case graph.CallStatusExternal:
			extCount++
		case graph.CallStatusAmbiguous:
			ambigCount++
			if cs.Reason == "ambiguous C# method overload" {
				sawAmbigReason = true
			}
		}
	}
	if extCount != 2 {
		t.Fatalf("ExternalCallSites = %d, want 2 (Console.WriteLine + string.Trim); sites=%+v", extCount, res.Graph.GetCallSites())
	}
	if ambigCount != 1 || !sawAmbigReason {
		t.Fatalf("AmbiguousCallSites = %d (sawAmbigReason=%v), want 1; sites=%+v", ambigCount, sawAmbigReason, res.Graph.GetCallSites())
	}
}
