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
	if err != nil || requests != 1 {
		t.Fatalf("Close() error = %v, requests = %d", err, requests)
	}
}

func TestCloseSkipsOtherEvents(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
	})
	for _, event := range []string{
		`{"action":"closed","issue":{"number":73,"state_reason":"completed"}}`,
		`{"action":"closed","issue":{"number":73}}`,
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
		if r.Method != http.MethodDelete || r.URL.Path != "/repos/flock-php/flock/issues/73/labels/no plans" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		_, _ = io.WriteString(w, `[]`)
	})
	err := Reopen(context.Background(), client, "flock-php", "flock", []byte(`{"action":"reopened","issue":{"number":73}}`))
	if err != nil || requests != 1 {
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
