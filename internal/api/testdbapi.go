package api

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strconv"

	"flock/internal/testdb"
)

// TestDatabaseRequest asks for the database of a test run of a project (see testdb.Request).
type TestDatabaseRequest = testdb.Request

// TestDatabase is the database of a test run (see testdb.Database).
type TestDatabase = testdb.Database

// TestDatabasesDropped names the databases a request dropped.
type TestDatabasesDropped struct {
	Dropped []string `json:"dropped"`
}

func registerTestDatabases(mux *http.ServeMux, b Backend) {
	manager := func(w http.ResponseWriter) *testdb.Manager {
		m := b.TestDatabases()
		if m == nil {
			writeError(w, http.StatusNotImplemented, errors.New("Flock gives test runs no databases on this platform"))
		}
		return m
	}
	respond := func(w http.ResponseWriter, dropped []string, err error) {
		if err != nil {
			code := http.StatusInternalServerError
			var notRun *testdb.NotRunError
			switch {
			case errors.As(err, &notRun):
				code = http.StatusConflict
			case errors.Is(err, testdb.ErrInvalid):
				code = http.StatusBadRequest
			}
			writeError(w, code, err)
			return
		}
		writeJSON(w, http.StatusOK, TestDatabasesDropped{Dropped: dropped})
	}

	// Makes the database of a run: the engine, the port, the project's database and the run's process.
	mux.HandleFunc("POST /v1/test-databases", func(w http.ResponseWriter, r *http.Request) {
		var req TestDatabaseRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("name the engine, the port, the project's database and the process of the run"))
			return
		}
		m := manager(w)
		if m == nil {
			return
		}
		db, err := m.Create(r.Context(), req)
		if err != nil {
			respond(w, nil, err)
			return
		}
		writeJSON(w, http.StatusOK, db)
	})
	// Drops the database of a run, and what parallel testing made of it. ?engine=…&port=… say
	// which server has it.
	mux.HandleFunc("DELETE /v1/test-databases/{name}", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		port, _ := strconv.Atoi(q.Get("port"))
		m := manager(w)
		if m == nil {
			return
		}
		dropped, err := m.Drop(r.Context(), TestDatabaseRequest{Engine: q.Get("engine"), Port: port, Name: r.PathValue("name")})
		respond(w, dropped, err)
	})
	// Drops the databases of the runs of a project that were killed: their process is gone.
	mux.HandleFunc("POST /v1/test-databases/sweep", func(w http.ResponseWriter, r *http.Request) {
		var req TestDatabaseRequest
		if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
			writeError(w, http.StatusBadRequest, errors.New("name the engine, the port and the prefix of the runs' databases"))
			return
		}
		m := manager(w)
		if m == nil {
			return
		}
		dropped, err := m.Sweep(r.Context(), req)
		respond(w, dropped, err)
	})
}

// CreateTestDatabase makes the database of a test run of the project's database (see testdb.Request).
// The error is a *testdb.NotRunError when Flock runs no server for the request.
func (c *Client) CreateTestDatabase(ctx context.Context, req TestDatabaseRequest) (TestDatabase, error) {
	var out TestDatabase
	err := c.send(ctx, http.MethodPost, "/v1/test-databases", req, &out)
	var remote *RemoteError
	if errors.As(err, &remote) && remote.Status == http.StatusConflict {
		return TestDatabase{}, &testdb.NotRunError{Why: remote.Message}
	}
	return out, err
}

// DropTestDatabase drops the database of a run and the ones parallel testing made of it. It names
// what it dropped.
func (c *Client) DropTestDatabase(ctx context.Context, req TestDatabaseRequest) ([]string, error) {
	query := url.Values{"engine": {req.Engine}, "port": {strconv.Itoa(req.Port)}}
	var out TestDatabasesDropped
	err := c.send(ctx, http.MethodDelete, "/v1/test-databases/"+url.PathEscape(req.Name)+"?"+query.Encode(), nil, &out)
	return out.Dropped, err
}

// SweepTestDatabases drops the databases of the runs of a project whose process is gone, and
// names what it dropped.
func (c *Client) SweepTestDatabases(ctx context.Context, req TestDatabaseRequest) ([]string, error) {
	var out TestDatabasesDropped
	err := c.send(ctx, http.MethodPost, "/v1/test-databases/sweep", req, &out)
	return out.Dropped, err
}
