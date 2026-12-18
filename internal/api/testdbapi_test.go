package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"flock/internal/testdb"
)

// testDBServer is a database server for test runs that keeps its databases' names.
type testDBServer struct{ databases []string }

func (s *testDBServer) Create(_ context.Context, name string) error {
	s.databases = append(s.databases, name)
	return nil
}

func (s *testDBServer) Drop(_ context.Context, name string) error {
	s.databases = slices.DeleteFunc(s.databases, func(d string) bool { return d == name })
	return nil
}

func (s *testDBServer) Databases(context.Context) ([]string, error) {
	return slices.Clone(s.databases), nil
}

// testDBBackend is a backend whose Flock runs PostgreSQL on 5432 for test runs, and nothing else.
func testDBBackend(t *testing.T, server testdb.Server) *fakeBackend {
	t.Helper()
	root := t.TempDir()
	return &fakeBackend{root: root, testDBs: testdb.New(func(engine string, port int) (testdb.Server, error) {
		if engine == testdb.PgSQL && port == 5432 {
			return server, nil
		}
		return nil, &testdb.NotRunError{Why: "Flock runs no " + engine + " server on 127.0.0.1:" + strconv.Itoa(port)}
	}, func(int) bool { return false }, filepath.Join(root, "test-databases.json"))}
}

func TestTestDatabasesAreMadeSweptAndDropped(t *testing.T) {
	server := &testDBServer{}
	srv := serve(t, testDBBackend(t, server), "")
	url := srv.URL + "/v1/test-databases"

	// create is what a run of the process pid is answered for the project's database acme, with
	// the rest of its request: the name of its database.
	create := func(pid int, rest string) string {
		t.Helper()
		resp, body := call(t, http.MethodPost, url, "", fmt.Sprintf(`{"engine":"pgsql","port":5432,"database":"acme","pid":%d%s}`, pid, rest))
		var db TestDatabase
		if resp.StatusCode != http.StatusOK || json.Unmarshal([]byte(body), &db) != nil || db.Prefix != "acme_testing_" {
			t.Fatalf("create: %d %s", resp.StatusCode, body)
		}
		return db.Name
	}
	name := create(42, "")
	if !regexp.MustCompile(`^acme_testing_00000042_[0-9a-f]{8}$`).MatchString(name) || !slices.Contains(server.databases, name) {
		t.Fatalf("the run got %q; the server has %v", name, server.databases)
	}
	// A run that keeps its database has it said in the name.
	kept := create(43, `,"keep":true`)
	if !regexp.MustCompile(`^acme_testing_keep_00000043_[0-9a-f]{8}$`).MatchString(kept) {
		t.Fatalf("a kept run got %q", kept)
	}

	for req, want := range map[string]int{
		`{"engine":"mysql","port":3307,"database":"acme","pid":42}`:  http.StatusConflict, // Flock runs none there
		`{"engine":"sqlite","port":5432,"database":"acme","pid":42}`: http.StatusBadRequest,
		`{"engine":"pgsql","port":5432,"database":"acme"}`:           http.StatusBadRequest,
		`not json`: http.StatusBadRequest,
	} {
		if resp, body := call(t, http.MethodPost, url, "", req); resp.StatusCode != want {
			t.Errorf("create %s: got %d %s, want %d", req, resp.StatusCode, body, want)
		}
	}
	if _, body := call(t, http.MethodPost, url, "", `{"engine":"mysql","port":3307,"database":"acme","pid":42}`); !strings.Contains(body, "Flock runs no mysql server on 127.0.0.1:3307") {
		t.Fatalf("the reason must come through: %s", body)
	}

	// The sweep names what it dropped: no process owns these runs. A kept database stays.
	resp, body := call(t, http.MethodPost, url+"/sweep", "", `{"engine":"pgsql","port":5432,"prefix":"acme_testing_"}`)
	if resp.StatusCode != http.StatusOK || !regexp.MustCompile(`"dropped":\["acme_testing_00000042_[0-9a-f]{8}"\]`).MatchString(body) {
		t.Fatalf("sweep: %d %s", resp.StatusCode, body)
	}
	if resp, body := call(t, http.MethodPost, url+"/sweep", "", `{"engine":"pgsql","port":5432,"prefix":"acme_testing"}`); resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("a prefix that isn't one: got %d %s", resp.StatusCode, body)
	}

	// The drop takes the run's database and its parallel workers', and nothing else: not the
	// project's own database, nor one that looks like a run's but wasn't made by Flock.
	name = create(44, "")
	server.databases = append(server.databases, name+"_test_1", name+"_test_12", "acme", "acme_testing_00000045_feedface")
	resp, body = call(t, http.MethodDelete, url+"/"+name+"?engine=pgsql&port=5432", "", "")
	if resp.StatusCode != http.StatusOK || strings.Contains(body, "acme_testing_00000045") || strings.Contains(body, `"acme"`) ||
		!regexp.MustCompile(`"dropped":\["`+regexp.QuoteMeta(name)+`_test_1","`+regexp.QuoteMeta(name)+`_test_12","`+regexp.QuoteMeta(name)+`"\]`).MatchString(body) {
		t.Fatalf("drop: %d %s", resp.StatusCode, body)
	}
	for _, notMade := range []string{"acme", "acme_testing_00000045_feedface"} {
		if resp, _ := call(t, http.MethodDelete, url+"/"+notMade+"?engine=pgsql&port=5432", "", ""); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("dropping %s, which Flock didn't make for a run: got %d, want 400", notMade, resp.StatusCode)
		}
	}
	if resp, _ := call(t, http.MethodDelete, url+"/"+name+"?engine=mysql&port=3306", "", ""); resp.StatusCode != http.StatusConflict {
		t.Fatalf("dropping on a server Flock doesn't run: got %d", resp.StatusCode)
	}
	if want := []string{kept, "acme", "acme_testing_00000045_feedface"}; !slices.Equal(server.databases, want) {
		t.Fatalf("nothing else may be dropped: %v", server.databases)
	}
	// A kept database goes when it is dropped by name.
	if resp, body := call(t, http.MethodDelete, url+"/"+kept+"?engine=pgsql&port=5432", "", ""); resp.StatusCode != http.StatusOK || !strings.Contains(body, kept) {
		t.Fatalf("drop kept: %d %s", resp.StatusCode, body)
	}
	if want := []string{"acme", "acme_testing_00000045_feedface"}; !slices.Equal(server.databases, want) {
		t.Fatalf("the server has %v, want %v", server.databases, want)
	}
}

func TestTestDatabasesNeedABackendThatHasThem(t *testing.T) {
	srv := serve(t, &fakeBackend{root: t.TempDir()}, "")
	for _, req := range [][3]string{
		{http.MethodPost, "/v1/test-databases", `{"engine":"pgsql","port":5432,"database":"acme","pid":1}`},
		{http.MethodPost, "/v1/test-databases/sweep", `{"engine":"pgsql","port":5432,"prefix":"acme_testing_"}`},
		{http.MethodDelete, "/v1/test-databases/acme_testing_00000001_00000000?engine=pgsql&port=5432", ""},
	} {
		if resp, _ := call(t, req[0], srv.URL+req[1], "", req[2]); resp.StatusCode != http.StatusNotImplemented {
			t.Errorf("%s %s: got %d, want 501", req[0], req[1], resp.StatusCode)
		}
	}
}

// The client tells a request Flock can't give a database (it runs no server there) from one that
// failed, so that a caller can go on after the first.
func TestClientSaysWhenFlockRunsNoServerForATestDatabase(t *testing.T) {
	server := &testDBServer{}
	b := testDBBackend(t, server)
	root, err := os.MkdirTemp("", "flk") // short: a Unix socket address is limited
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	socket := filepath.Join(root, "flockd.sock")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Skipf("no unix sockets here: %v", err)
	}
	srv := &http.Server{Handler: NewHandler(b, "")}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	client := NewClient(socket)
	ctx := context.Background()

	db, err := client.CreateTestDatabase(ctx, TestDatabaseRequest{Engine: testdb.PgSQL, Port: 5432, Database: "acme", PID: 42})
	if err != nil || db.Prefix != "acme_testing_" || !slices.Contains(server.databases, db.Name) {
		t.Fatalf("created: %+v %v (the server has %v)", db, err, server.databases)
	}
	var notRun *testdb.NotRunError
	_, err = client.CreateTestDatabase(ctx, TestDatabaseRequest{Engine: testdb.MySQL, Port: 3306, Database: "acme", PID: 42})
	if !errors.As(err, &notRun) || notRun.Why != "Flock runs no mysql server on 127.0.0.1:3306" {
		t.Fatalf("no server there: got %v", err)
	}
	var remote *RemoteError
	if _, err := client.CreateTestDatabase(ctx, TestDatabaseRequest{Engine: testdb.PgSQL, Port: 5432, Database: "", PID: 42}); !errors.As(err, &remote) || remote.Status != http.StatusBadRequest {
		t.Fatalf("an invalid request stays an error: got %v", err)
	}

	server.databases = append(server.databases, db.Name+"_test_1")
	dropped, err := client.DropTestDatabase(ctx, TestDatabaseRequest{Engine: testdb.PgSQL, Port: 5432, Name: db.Name})
	if err != nil || len(dropped) != 2 || len(server.databases) != 0 {
		t.Fatalf("dropped %v %v; the server has %v", dropped, err, server.databases)
	}
}
