package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"reflect"
	"testing"

	"github.com/Storytell-ai/chief-go/chief"
	"github.com/spf13/cobra"
)

const (
	hostA = "https://a.example.com"
	hostB = "https://b.example.com"
)

// twoHosts is a store with hostA current, both hosts holding a key.
func twoHosts() *credentials {
	return &credentials{Current: hostA, Hosts: map[string]*hostConfig{
		hostA: {Alias: "a", APIKey: "pat_a", Project: "proj_a"},
		hostB: {Alias: "b", APIKey: "pat_b", Project: "proj_b"},
	}}
}

// runLogout saves seed (nil leaves no credentials file), runs logout with args,
// and returns its decoded JSON output and the store as saved afterwards.
func runLogout(t *testing.T, seed *credentials, args ...string) (map[string]any, *credentials) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv(chief.EnvAPIKey, "")
	t.Setenv(chief.EnvBaseURL, "")
	if seed != nil {
		if err := seed.save(); err != nil {
			t.Fatalf("seed credentials: %v", err)
		}
	}
	creds, err := loadCredentials()
	if err != nil {
		t.Fatalf("load credentials: %v", err)
	}

	out := &bytes.Buffer{}
	state := &app{printer: &printer{out: out, err: out, json: true}, creds: creds}
	root := &cobra.Command{Use: "chief"}
	root.PersistentFlags().String("base-url", "", "")
	root.AddCommand(newLogoutCommand(state))
	if err := run(t.Context(), root, append([]string{"logout"}, args...)...); err != nil {
		t.Fatalf("logout: %v", err)
	}

	saved, err := loadCredentials()
	if err != nil {
		t.Fatalf("reload credentials: %v", err)
	}
	return decode[map[string]any](t, out.Bytes()), saved
}

func TestLogoutRemovesOnlyTheTargetHostsKey(t *testing.T) {
	for _, tc := range []struct {
		name   string
		args   []string
		target string
		other  string
	}{
		{name: "current host by default", target: hostA, other: hostB},
		{name: "base-url flag", args: []string{"--base-url", hostB + "/"}, target: hostB, other: hostA},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, saved := runLogout(t, twoHosts(), tc.args...)
			if got["base_url"] != tc.target || got["removed"] != true {
				t.Errorf("output = %v, want base_url %s removed true", got, tc.target)
			}

			before := twoHosts()
			want := before.host(tc.target)
			want.APIKey = ""
			if h := saved.host(tc.target); h == nil || *h != *want {
				t.Errorf("target saved as %+v, want %+v", h, want)
			}
			if h := saved.host(tc.other); h == nil || *h != *before.host(tc.other) {
				t.Errorf("other host saved as %+v, want %+v", h, before.host(tc.other))
			}
			if saved.Current != hostA {
				t.Errorf("current = %q, want %q", saved.Current, hostA)
			}
		})
	}
}

func TestLogoutWithNothingToRemoveSucceeds(t *testing.T) {
	for _, tc := range []struct {
		name string
		seed *credentials
		args []string
	}{
		{name: "no credentials file", args: []string{"--base-url", hostA}},
		{name: "host without a key", seed: &credentials{Current: hostA, Hosts: map[string]*hostConfig{hostA: {Project: "proj_a"}}}},
		{name: "unknown host", seed: twoHosts(), args: []string{"--base-url", "https://c.example.com"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, saved := runLogout(t, tc.seed, tc.args...)
			if got["removed"] != false {
				t.Errorf("output = %v, want removed false", got)
			}
			if tc.seed == nil {
				path, _ := credentialsPath()
				if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("stat %s: %v, want no file created", path, err)
				}
			} else if !reflect.DeepEqual(saved, tc.seed) {
				t.Errorf("saved %+v, want the store unchanged", saved)
			}
		})
	}
}

func TestDoctorReadsNoKeyAfterLogout(t *testing.T) {
	_, saved := runLogout(t, twoHosts(), "--base-url", hostB)

	out := &bytes.Buffer{}
	rc := resolveConfig(saved, configFlags{BaseURL: hostB, BaseURLSet: true})
	state := &app{printer: &printer{out: out, err: out, json: true}, creds: saved, resolved: &rc}
	root := &cobra.Command{Use: "chief"}
	root.AddCommand(newDoctorCommand(state))
	if err := run(t.Context(), root, "doctor"); err != nil {
		t.Fatalf("doctor: %v", err)
	}

	got := decode[map[string]any](t, out.Bytes())
	if got["api_key"] != "(empty)" || got["api_key_source"] != "default" {
		t.Errorf("doctor api_key = %v (%v), want (empty) (default)", got["api_key"], got["api_key_source"])
	}
}
