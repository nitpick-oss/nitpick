package wire

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTheNotaryClientNeverFollowsARedirect(t *testing.T) {
	var initial, redirected atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/next" {
			redirected.Add(1)
			w.WriteHeader(http.StatusTeapot)
			return
		}
		initial.Add(1)
		http.Redirect(w, r, "/next", http.StatusTemporaryRedirect)
	}))
	t.Cleanup(srv.Close)

	static, err := NewHTTPStore(srv.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	dynamic, err := NewHTTPStoreWithSource(srv.URL, func(context.Context) (string, error) { return "fixture", nil })
	if err != nil {
		t.Fatal(err)
	}
	for _, store := range []*HTTPStore{static, dynamic} {
		_, found, err := store.Get(t.Context(), "record")
		if found || err == nil || !strings.Contains(err.Error(), "status 307") {
			t.Errorf("Get found = %v, err = %v; want the original 307", found, err)
		}
	}
	if got := initial.Load(); got != 2 {
		t.Errorf("initial requests = %d, want 2", got)
	}
	if got := redirected.Load(); got != 0 {
		t.Errorf("redirected requests = %d, want 0", got)
	}
}

func TestNotaryWritesRequireNoContentStatus(t *testing.T) {
	for _, status := range []int{http.StatusNoContent, http.StatusOK, http.StatusCreated} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			var puts, deletes atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodPut:
					puts.Add(1)
				case http.MethodDelete:
					deletes.Add(1)
				}
				w.WriteHeader(status)
			}))
			t.Cleanup(srv.Close)
			store, err := NewHTTPStore(srv.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			for method, err := range map[string]error{
				http.MethodPut:    store.Put(t.Context(), Record{Hash: "record"}),
				http.MethodDelete: store.Clear(t.Context(), "record", "fixture"),
			} {
				if status == http.StatusNoContent {
					if err != nil {
						t.Errorf("%s: %v", method, err)
					}
				} else if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("status %d", status)) {
					t.Errorf("%s error = %v, want refusal of status %d", method, err, status)
				}
			}
			if puts.Load() != 1 || deletes.Load() != 1 {
				t.Errorf("requests: PUT = %d, DELETE = %d; want one each", puts.Load(), deletes.Load())
			}
		})
	}
}
