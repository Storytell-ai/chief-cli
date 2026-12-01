package main

import (
	"fmt"

	"github.com/Storytell-ai/chief-go/chief"
	"github.com/spf13/cobra"
)

func newLogoutCommand(state *app) *cobra.Command {
	return &cobra.Command{
		Use:         "logout",
		Short:       "Remove the saved API key for a Chief API host",
		Long:        "Remove the saved API key for the host named by --base-url, or the current host. The host's alias, project, and other settings stay so a later login reuses them. Succeeds when there is no key to remove.",
		Args:        cobra.NoArgs,
		Annotations: map[string]string{annotationSkipClient: "1"},
		RunE: func(cmd *cobra.Command, _ []string) error {
			creds := state.creds

			baseURL := creds.Current
			if cmd.Flags().Changed("base-url") {
				baseURL, _ = cmd.Flags().GetString("base-url")
			}
			if baseURL == "" {
				baseURL = chief.DefaultBaseURL
			}
			baseURL = normalizeBaseURL(baseURL)

			// The host entry stays: login reads its alias, project, and insecure
			// setting back as defaults, and Current may still point at it.
			h := creds.host(baseURL)
			removed := h != nil && h.APIKey != ""
			if removed {
				h.APIKey = ""
				if err := creds.save(); err != nil {
					return err
				}
			}

			p := state.printer
			return p.emit(map[string]any{"base_url": baseURL, "removed": removed}, func() {
				if removed {
					p.line(fmt.Sprintf("%s logged out of %s", p.ok.Render("✓"), baseURL))
					return
				}
				p.line(fmt.Sprintf("no saved API key for %s", baseURL))
			})
		},
	}
}
