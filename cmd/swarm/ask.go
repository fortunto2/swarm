package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/BurntSushi/toml"
	"github.com/fortunto2/swarm/internal/catalog"
	"github.com/fortunto2/swarm/internal/config"
	"github.com/fortunto2/swarm/internal/db"
	"github.com/fortunto2/swarm/internal/provider"
	"github.com/spf13/cobra"
)

// swarm ask: one question to whichever model the catalog and the quotas say, from any
// session, without a daemon, a profile or a task. Read-only unless --write.

type askOpts struct {
	tier                  int
	use, kind, notKind    string
	model, account, cat   string
	dir                   string
	write, asJSON, dryRun bool
	timeout               time.Duration
}

var kindAliases = map[string]string{"agy": "antigravity", "gemini": "antigravity", "google": "antigravity",
	"anthropic": "claude", "openai": "codex"}

func askFlags(c *cobra.Command, o *askOpts, tier int) {
	c.Flags().IntVar(&o.tier, "tier", tier, "weakest tier that will do: 1 strongest .. 4 cheapest")
	c.Flags().StringVar(&o.use, "use", o.use, "what for: "+strings.Join(catalog.Uses, ", "))
	c.Flags().StringVar(&o.kind, "provider", "", "only this CLI: claude, codex, antigravity (agy, gemini)")
	c.Flags().StringVar(&o.model, "model", "", "a catalog id or CLI model name, e.g. gemini, sonnet, fable")
	c.Flags().StringVar(&o.account, "account", "", "a provider id of the profile whose login and env to use")
	c.Flags().StringVar(&o.cat, "catalog", "", "models.toml to use (else $SWARM_MODELS, <profile>/models.toml, built-in)")
	c.Flags().StringVar(&o.dir, "dir", "", "directory the model works in (default: the current one)")
	c.Flags().BoolVar(&o.write, "write", false, "let it edit files in --dir (default: read-only)")
	c.Flags().BoolVar(&o.asJSON, "json", false, "print {model, reason, skipped, text} as JSON")
	c.Flags().BoolVar(&o.dryRun, "dry-run", false, "print the routing decision only, run nothing")
	c.Flags().DurationVar(&o.timeout, "timeout", 15*time.Minute, "kill the run after this long")
}

func askCmd() *cobra.Command {
	o := &askOpts{}
	c := &cobra.Command{
		Use:   "ask [prompt...]",
		Short: "Ask the cheapest model that will do (quota-aware); stdin is appended, e.g. a diff",
		Long: `Routes one prompt through the model catalog: the cheapest model at or above --tier, for
--use, whose quota group has min_remaining left (default 15%). The choice and what was
skipped go to stderr, and to the profile's board when one is set. Read-only by default.

  git diff | swarm ask --provider agy "review this diff: bugs only"
  swarm ask --tier 1 --use hard "why does this deadlock?" < trace.txt
  swarm ask --model fable "…"            # Fable only by name or an explicit --tier 1`,
		RunE: func(cmd *cobra.Command, args []string) error { return runAsk(cmd, o, args) },
	}
	askFlags(c, o, 3)
	return c
}

func secondOpinionCmd() *cobra.Command {
	o := &askOpts{use: "second-opinion", notKind: "claude"}
	c := &cobra.Command{
		Use:   "second-opinion [prompt...]",
		Short: "Ask a model of another family than Claude to check a diff or a claim (stdin appended)",
		Long: `swarm ask with --use second-opinion, never a Claude model: the point is a reader that does
not share the author's blind spots. Default tier 3 (Gemini via agy on today's catalog).

  git diff main | swarm second-opinion "find what is wrong with this change"`,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				args = []string{"Give a critical second opinion on the following. List concrete problems (wrong logic, " +
					"missed cases, false claims), most serious first; say plainly if you find none."}
			}
			return runAsk(cmd, o, args)
		},
	}
	askFlags(c, o, 3)
	return c
}

func runAsk(cmd *cobra.Command, o *askOpts, args []string) error {
	prompt := strings.Join(args, " ")
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice == 0 {
		// A background job inherits a stdin that never closes: the read then waits
		// forever and the run looks hung (five reviewers sat 40 min on it, 2026-12-20).
		// The wait stays, a slow producer (`cargo test | swarm ask`) is legitimate, but
		// it says so on stderr.
		waiting := time.AfterFunc(5*time.Second, func() {
			fmt.Fprintln(os.Stderr, "swarm ask: still waiting for stdin to close; if the prompt is all in arguments, run it with </dev/null")
		})
		in, err := io.ReadAll(io.LimitReader(os.Stdin, 4<<20))
		waiting.Stop()
		if err != nil {
			return err
		}
		if s := strings.TrimSpace(string(in)); s != "" {
			prompt = strings.TrimSpace(prompt + "\n\n" + s)
		}
	}
	if strings.TrimSpace(prompt) == "" && !o.dryRun {
		return errors.New("nothing to ask: give a prompt as arguments or on stdin")
	}
	cfg, profErr := optionalProfile()
	profileDir := ""
	if cfg != nil {
		profileDir = cfg.Dir
	}
	cat, err := catalog.Load(o.cat, profileDir)
	if err != nil {
		return err
	}
	var acct config.Provider
	if o.account != "" {
		if cfg == nil {
			return fmt.Errorf("--account needs a profile: %v", profErr)
		}
		p, ok := cfg.Providers[o.account]
		if !ok {
			return fmt.Errorf("--account %s: no such provider in profile %s", o.account, cfg.Profile.Name)
		}
		acct, o.kind = p, p.Kind
	}
	kind := o.kind
	if k, ok := kindAliases[kind]; ok {
		kind = k
	}
	if kind != "" && !slices.Contains(catalog.Kinds, kind) {
		return fmt.Errorf("--provider %q, want one of %v", o.kind, catalog.Kinds)
	}
	ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
	defer cancel()
	quotas := cat.Quotas(ctx, time.Now())
	choice, err := cat.Pick(catalog.Request{Tier: o.tier, Use: o.use, Kind: kind, NotKind: o.notKind, Model: o.model}, quotas)
	board := askBoard(cfg)
	if board != nil {
		defer board.Close()
	}
	if err != nil {
		if board != nil {
			board.Event(ctx, "ask", 0, "ask_refused", map[string]any{"error": err.Error(), "tier": o.tier, "use": o.use, "provider": kind})
		}
		return err
	}
	m := choice.Model
	fmt.Fprintf(cmd.ErrOrStderr(), "swarm ask: %s\n", choice.Reason)
	for _, s := range choice.Skipped {
		fmt.Fprintf(cmd.ErrOrStderr(), "swarm ask: skipped %s\n", s)
	}
	if board != nil {
		board.Event(ctx, "ask", 0, "ask_routed", map[string]any{"model": m.ID, "cli_model": m.Model, "kind": m.Kind,
			"tier": m.Tier, "reason": choice.Reason, "skipped": choice.Skipped, "write": o.write})
	}
	if o.dryRun {
		if o.asJSON {
			return printJSON(cmd.OutOrStdout(), choice)
		}
		return nil
	}
	dir := o.dir
	if dir == "" {
		if dir, err = os.Getwd(); err != nil {
			return err
		}
	}
	p := acct
	p.Kind = m.Kind
	p.Models = map[string]string{"review": m.Model, "job": m.Model, "A": m.Model, "B": m.Model}
	var prof config.Profile
	if cfg != nil {
		prof = cfg.Profile // secret_cmd, for an account whose env holds secret: references
	}
	start := time.Now()
	var text string
	failed := false
	if o.write {
		run, err := provider.Agent(m.ID, p, prof, nil)
		if err != nil {
			return err
		}
		res, err := run(ctx, prompt, dir)
		if err != nil {
			return err
		}
		text, failed = res.Text, res.Failed
	} else {
		run, err := provider.Reviewer(m.ID, p, prof, nil)
		if err != nil {
			return err
		}
		if text, err = run(ctx, prompt, dir); err != nil {
			if board != nil {
				board.Event(ctx, "ask", 0, "ask_failed", map[string]any{"model": m.ID, "error": err.Error()})
			}
			return err
		}
	}
	if board != nil {
		board.Event(ctx, "ask", 0, "ask_done", map[string]any{"model": m.ID, "seconds": int(time.Since(start).Seconds()), "failed": failed})
	}
	if o.asJSON {
		return printJSON(cmd.OutOrStdout(), map[string]any{"model": m, "reason": choice.Reason, "skipped": choice.Skipped,
			"text": text, "failed": failed})
	}
	fmt.Fprintln(cmd.OutOrStdout(), strings.TrimRight(text, "\n"))
	if failed {
		return fmt.Errorf("%s reported the run as failed", m.ID)
	}
	return nil
}

// optionalProfile: the profile when one is named (--profile or SWARM_PROFILE) and loads; ask
// works without one.
func optionalProfile() (*config.Config, error) {
	dir, err := config.ResolveProfileDir(profileFlag)
	if err != nil {
		return nil, err
	}
	return config.Load(dir)
}

// askBoard: the profile's database when it already exists, for the routing log; nil otherwise
// (ask never creates a profile's state).
func askBoard(cfg *config.Config) *db.DB {
	if cfg == nil {
		return nil
	}
	if _, err := os.Stat(cfg.DBPath()); err != nil {
		return nil
	}
	d, err := db.Open(cfg.DBPath())
	if err != nil {
		return nil
	}
	return d
}

func printJSON(w io.Writer, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(w, string(b))
	return err
}

func modelsCmd() *cobra.Command {
	var cat string
	var asJSON, dump bool
	c := &cobra.Command{
		Use:   "models",
		Short: "The model catalog with each quota group's remaining share, read now",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			cfg, _ := optionalProfile()
			dir := ""
			if cfg != nil {
				dir = cfg.Dir
			}
			if dump {
				if cat != "" || os.Getenv("SWARM_MODELS") != "" {
					c, err := catalog.Load(cat, dir)
					if err != nil {
						return err
					}
					return toml.NewEncoder(cmd.OutOrStdout()).Encode(c)
				}
				_, err := cmd.OutOrStdout().Write(catalog.Default)
				return err
			}
			c, err := catalog.Load(cat, dir)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			quotas := c.Quotas(ctx, time.Now())
			if asJSON {
				return printJSON(cmd.OutOrStdout(), map[string]any{"catalog": c, "quotas": quotas})
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 2, 4, 2, ' ', 0)
			fmt.Fprintf(w, "ID\tTIER\tKIND\tCLI MODEL\tGROUP\tLEFT\tUSES\n")
			for _, m := range c.Models {
				q := quotas[m.Group]
				left := "?"
				if q.Known {
					left = fmt.Sprintf("%.0f%%", q.Remaining)
				}
				name := m.Model
				if name == "" {
					name = "(cli default)"
				}
				id := m.ID
				if m.Rare {
					id += " (rare)"
				}
				fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\t%s\t%s\n", id, m.Tier, m.Kind, name, m.Group, left, strings.Join(m.Uses, ","))
			}
			_ = w.Flush()
			fmt.Fprintf(cmd.OutOrStdout(), "\ncatalog: %s; a group under %.0f%% is skipped\n", c.Source, c.MinRemaining)
			for _, g := range slices.Sorted(maps.Keys(c.Groups)) {
				q := quotas[g]
				state := "unknown"
				if q.Known {
					state = fmt.Sprintf("%.0f%% left", q.Remaining)
					if q.Resets != "" {
						state += ", resets " + q.Resets
					}
				}
				fmt.Fprintf(cmd.OutOrStdout(), "  %-8s %s (%s)\n", g, state, q.Source)
			}
			return nil
		},
	}
	c.Flags().StringVar(&cat, "catalog", "", "models.toml to use (else $SWARM_MODELS, <profile>/models.toml, built-in)")
	c.Flags().BoolVar(&asJSON, "json", false, "catalog and quotas as JSON")
	c.Flags().BoolVar(&dump, "dump", false, "print the catalog TOML (start of your own models.toml)")
	return c
}
