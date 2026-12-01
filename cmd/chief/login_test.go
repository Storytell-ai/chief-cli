package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/Storytell-ai/chief-go/chief"
	"github.com/spf13/cobra"
)

// fakeProjects is the API's projects list, accepting one key.
type fakeProjects struct {
	key  string
	mu   sync.Mutex
	seen []string
}

func (f *fakeProjects) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.seen = append(f.seen, r.Header.Get("X-API-Key"))
	f.mu.Unlock()
	if r.Header.Get("X-API-Key") != f.key {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	_ = json.NewEncoder(w).Encode(chief.ProjectPage{})
}

// runLogin runs login against api, with stdin as its standard input, under a
// parent holding the root's --api-key. The credentials file starts empty.
func runLogin(t *testing.T, api *fakeProjects, stdin string, args ...string) (*credentials, error) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	server := httptest.NewServer(api)
	t.Cleanup(server.Close)

	out := &bytes.Buffer{}
	state := &app{
		printer: &printer{out: out, err: out, json: true},
		creds:   &credentials{Current: server.URL, Hosts: map[string]*hostConfig{}},
	}
	root := &cobra.Command{Use: "chief"}
	root.PersistentFlags().String("api-key", "", "")
	root.AddCommand(newLoginCommand(state))
	root.SetIn(strings.NewReader(stdin))
	err := run(t.Context(), root, append([]string{"login"}, args...)...)

	saved, loadErr := loadCredentials()
	if loadErr != nil {
		t.Fatalf("load credentials: %v", loadErr)
	}
	return saved, err
}

func TestLoginSavesAVerifiedKey(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin string
		args  []string
	}{
		{name: "flag", args: []string{"--api-key", "pat_1"}},
		{name: "stdin", stdin: "  pat_1\n", args: []string{"--api-key-stdin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeProjects{key: "pat_1"}
			saved, err := runLogin(t, api, tc.stdin, tc.args...)
			if err != nil {
				t.Fatalf("login: %v", err)
			}
			if len(api.seen) != 1 || api.seen[0] != "pat_1" {
				t.Errorf("verified with %q, want [pat_1]", api.seen)
			}
			if h := saved.host(saved.Current); h == nil || h.APIKey != "pat_1" {
				t.Errorf("saved %+v for %q, want key pat_1", h, saved.Current)
			}
		})
	}
}

func TestLoginRefusesAKeyItCannotTake(t *testing.T) {
	for _, tc := range []struct {
		name  string
		stdin string
		args  []string
		want  string
	}{
		{name: "empty stdin", stdin: " \n", args: []string{"--api-key-stdin"}, want: "standard input is empty"},
		{name: "both flags", stdin: "pat_1\n", args: []string{"--api-key", "pat_1", "--api-key-stdin"}, want: "mutually exclusive"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			api := &fakeProjects{key: "pat_1"}
			saved, err := runLogin(t, api, tc.stdin, tc.args...)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("err = %v, want %q", err, tc.want)
			}
			if len(api.seen) > 0 || len(saved.Hosts) > 0 {
				t.Errorf("made %d requests and saved %d hosts", len(api.seen), len(saved.Hosts))
			}
		})
	}
}
