package pipeline_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/roshankumar0036singh/gographctx/internal/config"
	"github.com/roshankumar0036singh/gographctx/internal/graph"
	"github.com/roshankumar0036singh/gographctx/internal/pipeline"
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
		for _, target := range []string{"Domain::IStore::Save", "Domain::Order::Ship", "Tools::Extensions::Archive", "Domain::Audit::Log", "App::Handler::Helper", "Domain::Job::Job", "Domain::Job::Start", "Domain::Base::Inherited", "App::Handler::Many", "App::Handler::Run::Local"} {
			if !v.HasEdge(run, node(target), graph.EdgeCalls) {
				t.Errorf("missing call to %s", target)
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
}
