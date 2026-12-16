package issue

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestCloseAddsNoPlansLabel(t *testing.T) {
	var requests int
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method == http.MethodGet && r.URL.Path == "/repos/flock-php/flock/issues/73" {
			_, _ = io.WriteString(w, `{"number":73,"state":"closed","state_reason":"not_planned"}`)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/repos/flock-php/flock/issues/73/labels" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		var labels []string
		if err := json.NewDecoder(r.Body).Decode(&labels); err != nil {
			t.Error(err)
		}
		if len(labels) != 1 || labels[0] != "no plans" {
			t.Errorf("labels = %v, want [no plans]", labels)
		}
		_, _ = io.WriteString(w, `[]`)
	})
	err := Close(context.Background(), client, "flock-php", "flock", []byte(`{"action":"closed","issue":{"number":73,"state_reason":"not_planned"}}`))
	if err != nil || requests != 2 {
		t.Fatalf("Close() error = %v, requests = %d", err, requests)
	}
}

func TestCloseSkipsOtherEvents(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
	for _, event := range []string{
		`{"action":"opened","issue":{"number":73,"state_reason":"not_planned"}}`,
		`{"action":"closed"}`,
	} {
		if err := Close(context.Background(), client, "flock-php", "flock", []byte(event)); err != nil {
			t.Errorf("Close(%s): %v", event, err)
		}
	}
	if err := Close(context.Background(), client, "flock-php", "flock", []byte("{")); err == nil {
		t.Error("Close() accepted malformed JSON")
	}
}

func TestCloseReturnsLabelFailure(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, `{"number":73,"state":"closed","state_reason":"not_planned"}`)
			return
		}
		http.Error(w, "failure", http.StatusInternalServerError)
	})
	err := Close(context.Background(), client, "flock-php", "flock", []byte(`{"action":"closed","issue":{"number":73,"state_reason":"not_planned"}}`))
	if err == nil || !strings.Contains(err.Error(), `add "no plans" label to issue #73`) {
		t.Fatalf("Close() error = %v", err)
	}
}

func TestReopenRemovesNoPlansLabel(t *testing.T) {
	var requests int
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Method == http.MethodGet && r.URL.Path == "/repos/flock-php/flock/issues/73" {
			_, _ = io.WriteString(w, `{"number":73,"state":"open","labels":[{"name":"no plans"}]}`)
			return
		}
		if r.Method != http.MethodDelete || r.URL.Path != "/repos/flock-php/flock/issues/73/labels/no plans" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `[]`)
	})
	err := Reopen(context.Background(), client, "flock-php", "flock", []byte(`{"action":"reopened","issue":{"number":73}}`))
	if err != nil || requests != 2 {
		t.Fatalf("Reopen() error = %v, requests = %d", err, requests)
	}
}

func TestReopenHandlesMissingLabelAndErrors(t *testing.T) {
	for _, test := range []struct {
		status  int
		wantErr bool
	}{
		{status: http.StatusNotFound},
		{status: http.StatusInternalServerError, wantErr: true},
	} {
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodGet {
				_, _ = io.WriteString(w, `{"number":73,"state":"open","labels":[{"name":"no plans"}]}`)
				return
			}
			http.Error(w, "failure", test.status)
		})
		err := Reopen(context.Background(), client, "flock-php", "flock", []byte(`{"action":"reopened","issue":{"number":73}}`))
		if (err != nil) != test.wantErr {
			t.Errorf("status %d: Reopen() error = %v", test.status, err)
		}
	}
}

func TestReopenSkipsOtherEvents(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
	for _, event := range []string{`{"action":"closed","issue":{"number":73}}`, `{"action":"reopened"}`} {
		if err := Reopen(context.Background(), client, "flock-php", "flock", []byte(event)); err != nil {
			t.Errorf("Reopen(%s): %v", event, err)
		}
	}
}

func TestReconciliationUsesCurrentIssueInsteadOfEvent(t *testing.T) {
	tests := []struct {
		name, action, issue, method string
	}{
		{"delayed close after reopening", "closed", `{"state":"open","labels":[{"name":"no plans"}]}`, http.MethodDelete},
		{"delayed reopen after closure", "reopened", `{"state":"closed","state_reason":"not_planned"}`, http.MethodPost},
		{"completed closure removes label", "closed", `{"state":"closed","state_reason":"completed","labels":[{"name":"no plans"}]}`, http.MethodDelete},
		{"already labeled", "closed", `{"state":"closed","state_reason":"not_planned","labels":[{"name":"no plans"}]}`, ""},
		{"already absent", "reopened", `{"state":"open"}`, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var writes []string
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					_, _ = io.WriteString(w, test.issue)
					return
				}
				writes = append(writes, r.Method)
				_, _ = io.WriteString(w, `[]`)
			})
			event := []byte(`{"action":"` + test.action + `","issue":{"number":73}}`)
			var err error
			if test.action == "closed" {
				err = Close(context.Background(), client, "flock-php", "flock", event)
			} else {
				err = Reopen(context.Background(), client, "flock-php", "flock", event)
			}
			if err != nil {
				t.Fatal(err)
			}
			if (test.method == "" && len(writes) != 0) || (test.method != "" && (len(writes) != 1 || writes[0] != test.method)) {
				t.Fatalf("writes = %v, want %q", writes, test.method)
			}
		})
	}
}

func TestReconciliationHandlesIssueReadErrors(t *testing.T) {
	for _, status := range []int{http.StatusNotFound, http.StatusInternalServerError} {
		client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				t.Errorf("unexpected write %s", r.Method)
			}
			http.Error(w, "failure", status)
		})
		err := Close(context.Background(), client, "flock-php", "flock", []byte(`{"action":"closed","issue":{"number":73}}`))
		if (err != nil) != (status != http.StatusNotFound) {
			t.Errorf("status %d: error = %v", status, err)
		}
	}
}
