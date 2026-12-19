package catalog

import (
	"encoding/json"
	"runtime"
	"strings"
	"testing"
)

// TestCatalogEntriesCarryManagedLogs checks the researched managed_logs value of every catalog
// service (issue #285): as Flock launches them, none rotates its own logs, so every entry is
// false - and the key is present in the catalog JSON and survives a round trip.
func TestCatalogEntriesCarryManagedLogs(t *testing.T) {
	m, _, _ := newTestManager(t, Kinds(runtime.GOOS)...)

	cat := m.Catalog()
	if len(cat.Services) != 9 {
		t.Fatalf("catalog has %d services, want 9", len(cat.Services))
	}
	for _, e := range cat.Services {
		if e.ManagedLogs {
			t.Errorf("%s: managed_logs is true, want false (it does not rotate its own logs as launched)", e.ID)
		}
	}

	raw, err := json.Marshal(cat)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"managed_logs":false`) {
		t.Fatalf("catalog JSON has no managed_logs key: %s", raw)
	}
	var back Catalog
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	for i, e := range back.Services {
		if e.ManagedLogs != cat.Services[i].ManagedLogs || e.ID != cat.Services[i].ID {
			t.Fatalf("round trip changed entry %d: %+v vs %+v", i, e, cat.Services[i])
		}
	}
}

// TestManagedLogsFlowsFromKindToEntry: a kind that manages its own logs says so in its entry.
func TestManagedLogsFlowsFromKindToEntry(t *testing.T) {
	kind := testKind()
	kind.ManagedLogs = true
	m, _, _ := newTestManager(t, kind)

	e, ok := m.Catalog().Find("mysql")
	if !ok {
		t.Fatal("mysql is not in the catalog")
	}
	if !e.ManagedLogs {
		t.Fatal("entry lost the kind's managed_logs")
	}
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"managed_logs":true`) {
		t.Fatalf("entry JSON has no managed_logs:true: %s", raw)
	}
}
