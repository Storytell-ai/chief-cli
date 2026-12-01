package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Storytell-ai/chief-go/chief"
	"github.com/spf13/cobra"
)

// followEvery bounds one wait of --follow, so that words keep coming out while
// someone talks without the pause a wait otherwise ends at.
const followEvery = 30 * time.Second

const (
	// notifyIdle paces --notify between waits: one that starts while nothing is
	// being recorded returns at once.
	notifyIdle = 10 * time.Second
	// notifyRetry is the first pause after a failed wait, doubling to
	// notifyRetryMax.
	notifyRetry    = time.Second
	notifyRetryMax = time.Minute
)

type captureWaitFlags struct {
	captureScopeFlags
	cursor      string
	captureID   string
	live        bool
	follow      bool
	timeout     time.Duration
	screenshots string
	notify      bool
	key         int
}

func newCapturesWaitCommand(state *app) *cobra.Command {
	f := &captureWaitFlags{}
	cmd := &cobra.Command{
		Use:   "wait",
		Short: "Wait for your captures to change",
		Long: "wait blocks until nothing is being recorded any more, which is when who said what has settled, and prints what " +
			"changed since the cursor. If nothing is being recorded it prints that at once. With --live it prints what came as " +
			"soon as there is a pause. If it is interrupted or times out while something is still being recorded, it prints " +
			"none of the words, and waiting again brings them. Waiting again from the cursor it prints misses nothing. With --notify " +
			"it runs until interrupted and, each time recording stops, prints the entries new to each capture since it last printed " +
			"it. Piped, for a monitor that wakes an agent, that is one line per capture with how many of each sort came and how " +
			"to read them, but none of their words. With --key it prints only while its session is the one `chief captures " +
			"listening` marked last.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return runCapturesWait(cmd.Context(), state, f, followEvery)
		},
	}
	cmd.Flags().StringVar(&f.cursor, "cursor", "", "wait for what changes after this cursor (default from now)")
	cmd.Flags().StringVar(&f.captureID, "capture", "", "wait for this capture alone, in any project")
	cmd.Flags().BoolVar(&f.live, "live", false, "print what comes as it comes; who said it can still change")
	cmd.Flags().BoolVar(&f.follow, "follow", false, "keep printing what comes, one JSON object per line when piped (implies --live)")
	cmd.Flags().DurationVar(&f.timeout, "timeout", 0, "stop waiting after this long, with an empty result if nothing came (0 waits for as long as it takes)")
	cmd.Flags().StringVar(&f.screenshots, "screenshots", "", "save new screenshots in this directory")
	cmd.Flags().BoolVar(&f.notify, "notify", false, "run until interrupted, printing what came into each capture each time recording stops")
	cmd.Flags().IntVar(&f.key, "key", 0, "with --notify, print only while this session, by its Claude Code's process id, is the one active last")
	for _, other := range []string{"live", "follow", "timeout", "screenshots"} {
		cmd.MarkFlagsMutuallyExclusive("notify", other)
	}
	f.register(cmd)
	return cmd
}

// captureUpdates is what a wait brought. Next is the command that goes on from
// it.
type captureUpdates struct {
	Notice string `json:"notice,omitempty"`
	*chief.CaptureChangesResponse
	Screenshots []savedScreenshot `json:"screenshots,omitempty"`
	Next        string            `json:"next,omitempty"`
}

type savedScreenshot struct {
	CaptureID string `json:"capture_id"`
	EntryID   string `json:"entry_id"`
	Path      string `json:"path,omitempty"`
	Error     string `json:"error,omitempty"`
}

func runCapturesWait(ctx context.Context, state *app, f *captureWaitFlags, every time.Duration) error {
	if f.key != 0 && !f.notify {
		return errors.New("--key goes with --notify")
	}
	opts := chief.WaitOptions{Cursor: f.cursor, CaptureID: f.captureID, UntilStopped: !f.live && !f.follow}
	if f.captureID == "" {
		project, err := f.project(state)
		if err != nil {
			return err
		}
		opts.ProjectID = project
	}
	var dir *screenshotDir
	if f.screenshots != "" {
		var err error
		if dir, err = openScreenshotDir(f.screenshots); err != nil {
			return err
		}
		defer func() { _ = dir.root.Close() }()
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	// A second Ctrl-C ends the command even while it is still finishing up.
	context.AfterFunc(ctx, stop)
	waitCtx := ctx
	if f.timeout > 0 {
		var cancel context.CancelFunc
		waitCtx, cancel = context.WithTimeout(ctx, f.timeout)
		defer cancel()
	}

	if f.notify {
		return notifyCaptures(ctx, state, opts, f.key, notifyIdle, notifyRetry)
	}
	if f.follow {
		return followCaptures(ctx, waitCtx, state, opts, dir, every)
	}
	page, err := state.chief.Captures.Wait(waitCtx, opts)
	if chief.IsGone(err) {
		return errors.New("changes as old as this cursor are no longer kept: read the captures again with " +
			"`chief captures read`, and wait from the cursor it prints")
	}
	if err != nil {
		return err
	}

	updates := captureUpdates{CaptureChangesResponse: page, Screenshots: saveScreenshots(ctx, state, dir, page), Next: f.next(state, page)}
	if len(page.Data) > 0 {
		updates.Notice = captureRules
		if len(page.Recording) > 0 {
			updates.Notice += " " + captureStillRecording
		}
	}
	return state.printer.emitPiped(updates, func() {
		p := state.printer
		switch {
		case page.Recording == nil:
			p.line("the Chief API did not answer in time")
		case len(page.Recording) > 0 && !f.live:
			p.line(fmt.Sprintf("still recording: %d entries so far, printed once it stops", page.Held))
		case len(page.Data) == 0:
			p.line("nothing came")
		}
		if page.Recording != nil && len(page.Recording) == 0 {
			p.line("nothing is being recorded")
		}
		renderUpdates(p, updates)
		p.line("")
		p.kv("Go on waiting", updates.Next)
	})
}

// next is the command that goes on from page. While nothing is being recorded it
// is one with --live: without it the command would return at once, and an agent
// told to run it would spin.
func (f *captureWaitFlags) next(state *app, page *chief.CaptureChangesResponse) string {
	args := []string{"chief captures wait"}
	if page.Cursor != "" {
		args = append(args, "--cursor "+page.Cursor)
	}
	switch {
	case f.captureID != "":
		args = append(args, "--capture "+f.captureID)
	case f.allProjects:
		args = append(args, "--all-projects")
	case state.resolved.ProjectSource == "flag" && state.resolved.Project != "":
		args = append(args, "--project "+state.resolved.Project)
	}
	stopped := page.Recording != nil && len(page.Recording) == 0 && !page.HasMore
	if f.live || stopped {
		args = append(args, "--live")
	}
	if f.timeout > 0 {
		args = append(args, "--timeout "+f.timeout.String())
	}
	if f.screenshots != "" {
		args = append(args, "--screenshots "+shellQuote(f.screenshots))
	}
	return strings.Join(args, " ")
}

// shellQuote quotes s for a POSIX shell.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// followCaptures prints changes until waitCtx ends, and what is being recorded
// whenever that changes. A change that came before a cursor too old is lost, and
// said to be: it starts over from now. ctx outlives waitCtx's timeout, for the
// screenshots of what came last.
func followCaptures(
	ctx, waitCtx context.Context, state *app, opts chief.WaitOptions, dir *screenshotDir, every time.Duration,
) error {
	rules := captureRules
	var recording []string
	for waitCtx.Err() == nil {
		page, err := waitAtMost(waitCtx, state, opts, every)
		if chief.IsGone(err) && opts.Cursor != "" {
			opts.Cursor = ""
			const missed = "Changes as old as the cursor are no longer kept, so some were missed: read the captures again. Following from now."
			if err := emitLine(state.printer, map[string]string{"notice": missed}, func() { state.printer.line(missed) }); err != nil {
				return err
			}
			continue
		}
		if err != nil {
			return err
		}
		opts.Cursor = page.Cursor

		turned := recording != nil && page.Recording != nil && !slices.Equal(recording, page.Recording)
		if page.Recording != nil {
			recording = page.Recording
		}
		if len(page.Data) == 0 && !turned {
			continue
		}
		notice := rules
		switch {
		case len(page.Recording) > 0:
			notice = strings.TrimSpace(notice + " " + captureStillRecording)
		case turned:
			notice = strings.TrimSpace(notice + " Recording stopped: who said what should have settled. Go by the last version of each entry.")
		}
		updates := captureUpdates{Notice: notice, CaptureChangesResponse: page, Screenshots: saveScreenshots(ctx, state, dir, page)}
		err = emitLine(state.printer, updates, func() {
			if turned && len(page.Recording) == 0 {
				state.printer.line(state.printer.subtle.Render("recording stopped"))
			}
			if turned && len(page.Recording) > 0 {
				state.printer.line(state.printer.subtle.Render("recording " + strings.Join(page.Recording, ", ")))
			}
			renderUpdates(state.printer, updates)
		})
		if err != nil {
			return err
		}
		rules = ""
	}
	return nil
}

// notifyCaptures prints what came into each capture that changed by the time
// nothing is being recorded, until ctx ends: once for each time it brings an
// entry this process hasn't printed that capture for, and of those entries only.
// A rename, or a change to who said an entry already printed for, wakes no one.
// With a key other than 0 it counts as that session's being active once it
// starts, and prints only while no live session was active later; what it holds
// back stays printed for, so that a switch of sessions doesn't replay it. Only a
// credential that is rejected or lacks the scope ends it early: whoever runs it
// takes an exit as a reason to stop listening. A cursor too old starts over from
// now, letting go of what it missed.
func notifyCaptures(ctx context.Context, state *app, opts chief.WaitOptions, key int, idle, retry time.Duration) error {
	opts.UntilStopped = true
	backoff := retry
	if key != 0 {
		_ = touchListening(key, time.Now())
	}
	// announced is the entry ids printed for, by capture. It grows by an id per
	// entry for as long as the process runs.
	announced := map[string]map[string]bool{}
	for ctx.Err() == nil {
		page, err := state.chief.Captures.Wait(ctx, opts)
		apiErr, _ := chief.IsAPIError(err)
		switch {
		case apiErr != nil && (apiErr.StatusCode == http.StatusUnauthorized || apiErr.StatusCode == http.StatusForbidden):
			return err
		case chief.IsGone(err) && opts.Cursor != "":
			opts.Cursor = ""
			continue
		case err != nil:
			pause(ctx, backoff)
			backoff = min(2*backoff, notifyRetryMax)
			continue
		}
		backoff = retry
		// Recording is nil or still going only when ctx ended mid-wait.
		if len(page.Recording) > 0 || page.Recording == nil {
			continue
		}
		opts.Cursor = page.Cursor
		for _, c := range page.Data {
			if c.Deleted {
				continue
			}
			seen := announced[c.CaptureID]
			if seen == nil {
				seen = map[string]bool{}
				announced[c.CaptureID] = seen
			}
			var fresh []chief.CaptureEntry
			for _, e := range c.Entries {
				if !e.Deleted && !seen[e.EntryID] {
					seen[e.EntryID] = true
					fresh = append(fresh, e.CaptureEntry)
				}
			}
			if len(fresh) == 0 || key != 0 && !newestListening(key) {
				continue
			}
			if err := printNew(state.printer, c, fresh); err != nil {
				return err
			}
		}
		pause(ctx, idle)
	}
	return nil
}

// printNew prints what came into a capture. Off a terminal, where an agent reads
// it, that is only how many entries of each sort came, the capture's title cut
// short, and where to read it. There the title's double quotes become single
// ones, so that none of it can pass for the rest of the line.
func printNew(p *printer, c chief.CaptureChange, fresh []chief.CaptureEntry) error {
	title, read, counts := truncateName(oneLine(c.Title), 80), "chief captures read "+c.CaptureID, countNew(fresh)
	switch {
	case p.json:
		return p.writeJSONLine(struct {
			CaptureID string     `json:"capture_id"`
			Title     string     `json:"title"`
			Read      string     `json:"read"`
			New       newEntries `json:"new"`
		}{c.CaptureID, title, read, counts})
	case p.tty:
		p.line(p.header.Render(oneLine(c.Title)) + " · " + p.subtle.Render(c.CaptureID))
		for _, e := range fresh {
			renderCaptureEntry(p, e)
		}
		p.line("")
	default:
		p.line(fmt.Sprintf(`Chief capture %s ("%s"): %s. Read it with the chief MCP read_capture tool (capture_id %s), or run: %s`,
			c.CaptureID, strings.ReplaceAll(title, `"`, "'"), counts, c.CaptureID, read))
	}
	return nil
}

// newEntries is how many new entries of each sort a capture has. Other is
// those of a sort none of the rest names, such as an emphasis or a suggestion.
type newEntries struct {
	Spoken        int `json:"spoken"`
	SpokenFromYou int `json:"spoken_from_you"`
	Typed         int `json:"typed"`
	Screenshots   int `json:"screenshots"`
	Other         int `json:"other"`
}

func countNew(entries []chief.CaptureEntry) newEntries {
	var n newEntries
	for _, e := range entries {
		switch {
		case e.EndedAt != nil:
			n.Spoken++
			if e.Author == chief.CaptureAuthorUser {
				n.SpokenFromYou++
			}
		case e.Kind == chief.CaptureEntryScreenshot:
			n.Screenshots++
		case e.Kind == chief.CaptureEntryThought && e.Author == chief.CaptureAuthorUser:
			n.Typed++
		default:
			n.Other++
		}
	}
	return n
}

// String lists the counts that aren't zero, as in "3 new spoken lines (2 from
// you) and 1 new screenshot".
func (n newEntries) String() string {
	var parts []string
	if n.Spoken > 0 {
		spoken := counted(n.Spoken, "new spoken line", "new spoken lines")
		if n.SpokenFromYou > 0 && n.SpokenFromYou < n.Spoken {
			spoken += fmt.Sprintf(" (%d from you)", n.SpokenFromYou)
		}
		parts = append(parts, spoken)
	}
	for _, c := range []struct {
		n         int
		one, many string
	}{
		{n.Typed, "new typed note from you", "new typed notes from you"},
		{n.Screenshots, "new screenshot", "new screenshots"},
		{n.Other, "new entry", "new entries"},
	} {
		if c.n > 0 {
			parts = append(parts, counted(c.n, c.one, c.many))
		}
	}
	if len(parts) < 2 {
		return strings.Join(parts, "")
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}

func counted(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func pause(ctx context.Context, d time.Duration) {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-timer.C:
	}
}

func waitAtMost(
	ctx context.Context, state *app, opts chief.WaitOptions, every time.Duration,
) (*chief.CaptureChangesResponse, error) {
	ctx, cancel := context.WithTimeout(ctx, every)
	defer cancel()
	return state.chief.Captures.Wait(ctx, opts)
}

// emitLine is emitPiped for one of many objects, each on a line of its own even
// on a terminal.
func emitLine(p *printer, v any, human func()) error {
	if p.json || !p.tty {
		return p.writeJSONLine(v)
	}
	human()
	return nil
}

// saveScreenshots saves the screenshots page brought in dir, unless that is nil,
// named by their entry ids. One that can't be saved is reported with its cause:
// the page's cursor is past it, so no later wait brings it.
func saveScreenshots(ctx context.Context, state *app, dir *screenshotDir, page *chief.CaptureChangesResponse) []savedScreenshot {
	if dir == nil {
		return nil
	}
	var saved []savedScreenshot
	for _, c := range page.Data {
		for _, e := range c.Entries {
			if e.Deleted || e.Kind != chief.CaptureEntryScreenshot {
				continue
			}
			shot := savedScreenshot{CaptureID: c.CaptureID, EntryID: e.EntryID}
			path, err := saveScreenshot(ctx, state, dir, c.CaptureID, e.EntryID)
			if err != nil {
				shot.Error = err.Error()
			}
			shot.Path = path
			saved = append(saved, shot)
		}
	}
	return saved
}

func saveScreenshot(ctx context.Context, state *app, dir *screenshotDir, captureID, entryID string) (string, error) {
	if !fileSafeID.MatchString(entryID) {
		return "", fmt.Errorf("entry id %q can't name a file", entryID)
	}
	data, _, err := state.chief.Captures.GetScreenshot(ctx, captureID, entryID)
	if err != nil {
		return "", err
	}
	return dir.save(entryID+screenshotExt, data)
}

func renderUpdates(p *printer, u captureUpdates) {
	if u.Notice != "" {
		p.line(p.subtle.Render(u.Notice))
	}
	for _, c := range u.Data {
		p.line("")
		if c.Deleted {
			p.line(p.header.Render("Deleted capture") + " " + p.subtle.Render(c.CaptureID))
			continue
		}
		p.line(p.header.Render(oneLine(c.Title)) + " " + p.subtle.Render(c.CaptureID))
		if len(c.Entries) == 0 {
			p.line("  changed, but none of its entries did: `chief captures read " + c.CaptureID + "` has them")
		}
		for _, e := range c.Entries {
			if e.Deleted {
				p.line("")
				p.line(p.subtle.Render("["+e.At.Format(time.RFC3339)+"]") + " " + p.key.Render("Deleted") + " " + p.subtle.Render(e.EntryID))
				continue
			}
			renderCaptureEntry(p, e.CaptureEntry)
		}
	}
	for _, s := range u.Screenshots {
		if s.Error != "" {
			p.line(fmt.Sprintf("%s screenshot %s not saved: %s", p.fail.Render("✗"), s.EntryID, oneLine(s.Error)))
			continue
		}
		p.line(fmt.Sprintf("%s screenshot %s saved as %s", p.ok.Render("✓"), s.EntryID, s.Path))
	}
}
