package main

// Several Claude Code sessions can each run `chief captures wait --notify`, and
// a finished recording should wake only the one the user is working in. Each
// session's hooks run `chief captures listening` whenever the user acts in it,
// and the notifier of the session that acted last is the one that prints.

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"github.com/spf13/cobra"
)

func newCapturesListeningCommand() *cobra.Command {
	var key int
	cmd := &cobra.Command{
		Use:   "listening",
		Short: "Mark a session as the one --notify wakes",
		Long: "listening records that the session whose key is --key, the process id of the Claude Code that runs it, was just " +
			"active, so that `chief captures wait --notify --key` prints only in the session active last. It prints nothing and " +
			"succeeds even when it can't record, as it runs from hooks.",
		Args: cobra.NoArgs,
		// Replaces the root's, which builds no client with the skip-client
		// annotation but still fails on credentials this command never reads.
		PersistentPreRunE: func(*cobra.Command, []string) error { return nil },
		RunE: func(_ *cobra.Command, _ []string) error {
			_ = touchListening(key, time.Now())
			return nil
		},
	}
	cmd.Flags().IntVar(&key, "key", 0, "process id of the session's Claude Code")
	_ = cmd.MarkFlagRequired("key")
	return cmd
}

// listeningPath is the file of when each session was last active, by key, in
// Unix milliseconds.
func listeningPath() (string, error) {
	path, err := credentialsPath()
	if err != nil {
		return "", err
	}
	return filepath.Join(filepath.Dir(path), "listening.json"), nil
}

// readListening is the sessions last active, empty when the file is missing or
// unreadable.
func readListening(path string) map[string]int64 {
	active := map[string]int64{}
	if raw, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(raw, &active)
	}
	return active
}

// touchListening records key as active at now and forgets the sessions whose
// process is gone. Two sessions touching at once can lose one of the touches,
// which that session's next one makes up for.
func touchListening(key int, now time.Time) error {
	path, err := listeningPath()
	if err != nil {
		return err
	}
	active := readListening(path)
	for k := range active {
		if !processAlive(k) {
			delete(active, k)
		}
	}
	active[strconv.Itoa(key)] = now.UnixMilli()
	raw, err := json.Marshal(active)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "listening-*.json")
	if err != nil {
		return err
	}
	_, err = tmp.Write(raw)
	if err := errors.Join(err, tmp.Close()); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		_ = os.Remove(tmp.Name())
		return err
	}
	return nil
}

// newestListening reports whether no session whose process is alive was active
// later than key's, so that a tie wakes both rather than neither.
func newestListening(key int) bool {
	path, err := listeningPath()
	if err != nil {
		return true
	}
	active := readListening(path)
	mine := active[strconv.Itoa(key)]
	for k, at := range active {
		if at > mine && processAlive(k) {
			return false
		}
	}
	return true
}

// processAlive reports whether the process whose id is key exists. A process id
// reused after a session ended passes for that session.
func processAlive(key string) bool {
	pid, err := strconv.Atoi(key)
	if err != nil || pid <= 0 {
		return false
	}
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	defer func() { _ = p.Release() }()
	err = p.Signal(syscall.Signal(0))
	// Windows can't send signal 0, but there FindProcess already failed for a
	// process that is gone.
	return err == nil || errors.Is(err, syscall.EPERM) || runtime.GOOS == "windows" && !errors.Is(err, os.ErrProcessDone)
}
