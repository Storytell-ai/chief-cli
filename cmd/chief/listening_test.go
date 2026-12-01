package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

// writeListening replaces the sessions' last activity with active.
func writeListening(t *testing.T, active map[int]time.Time) {
	t.Helper()
	raw := map[string]int64{}
	for pid, at := range active {
		raw[strconv.Itoa(pid)] = at.UnixMilli()
	}
	path, err := listeningPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(raw)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, encoded, 0o600); err != nil {
		t.Fatal(err)
	}
}

// deadPID is the id of a process that has ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestCapturesListeningMarksTheSessionAndForgetsTheGone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	me, other, dead := os.Getpid(), os.Getppid(), deadPID(t)
	earlier := time.Now().Add(-time.Hour)
	writeListening(t, map[int]time.Time{me: earlier, other: earlier, dead: earlier})

	state, out := testApp(t, &fakeCaptures{}, false)
	before := time.Now().UnixMilli()
	if err := run(t.Context(), newCapturesCommand(state), "listening", "--key", strconv.Itoa(me)); err != nil {
		t.Fatalf("listening: %v", err)
	}
	if out.Len() > 0 {
		t.Errorf("printed %s", out)
	}
	path, err := listeningPath()
	if err != nil {
		t.Fatal(err)
	}
	active := readListening(path)
	if len(active) != 2 || active[strconv.Itoa(me)] < before || active[strconv.Itoa(other)] != earlier.UnixMilli() {
		t.Errorf("recorded %v, want %d marked now and %d kept", active, me, other)
	}
}

func TestCapturesListeningSucceedsWhenItCantRecord(t *testing.T) {
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_CONFIG_HOME", notADir)
	state, out := testApp(t, &fakeCaptures{}, false)
	if err := run(t.Context(), newCapturesCommand(state), "listening", "--key", strconv.Itoa(os.Getpid())); err != nil || out.Len() > 0 {
		t.Errorf("got %v, printed %q", err, out)
	}
}

// TestNewestListeningPassesOverTheGone pins that a session active later whose
// process has ended holds back no one.
func TestNewestListeningPassesOverTheGone(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	me, other, now := os.Getpid(), os.Getppid(), time.Now()
	writeListening(t, map[int]time.Time{me: now, deadPID(t): now.Add(time.Hour)})
	if !newestListening(me) {
		t.Error("a session that ended held this one back")
	}
	writeListening(t, map[int]time.Time{me: now, other: now.Add(time.Hour)})
	if newestListening(me) {
		t.Error("a session active later didn't hold this one back")
	}
}
