package cmd

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/exec"
	"runtime"
	"strings"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/spf13/cobra"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/upgrade"
	"github.com/nextlevelbuilder/goclaw/pkg/protocol"
)

func doctorCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "doctor",
		Short: "Check system environment and configuration health",
		Run: func(cmd *cobra.Command, args []string) {
			runDoctor()
		},
	}
}

func runDoctor() {
	runDoctorTo(os.Stdout, newDefaultDoctorEnv())
}

func runDoctorTo(w io.Writer, env *doctorEnv) {
	if env == nil {
		env = newDefaultDoctorEnv()
	}

	fmt.Fprintln(w, "goclaw doctor")
	fmt.Fprintf(w, "  Version:  %s%s (protocol %d)\n", Version, commitSuffix(), protocol.ProtocolVersion)
	fmt.Fprintf(w, "  OS:       %s/%s\n", env.goos, runtime.GOARCH)
	fmt.Fprintf(w, "  Go:       %s\n", runtime.Version())
	fmt.Fprintln(w)

	// Config
	cfgPath := resolveConfigPath()
	fmt.Fprintf(w, "  Config:   %s", cfgPath)
	if _, err := env.stat(cfgPath); err != nil {
		fmt.Fprintln(w, " (NOT FOUND)")
	} else {
		fmt.Fprintln(w, " (OK)")
	}

	cfg, err := config.Load(cfgPath)
	if err != nil {
		fmt.Fprintf(w, "  Config load error: %s\n", err)
		results := runManagedRuntimeChecks(env, nil, cfgPath)
		failures, warnings := renderManagedRuntimeChecks(w, results)
		printDoctorSummary(w, failures, warnings)
		return
	}

	// Database
	var db *sql.DB
	if cfg.Database.PostgresDSN == "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  Database:")
		fmt.Fprintf(w, "    %-12s NOT CONFIGURED (set GOCLAW_POSTGRES_DSN)\n", "Status:")
	} else {
		fmt.Fprintln(w)
		fmt.Fprintln(w, "  Database:")
		var dbErr error
		db, dbErr = sql.Open("pgx", cfg.Database.PostgresDSN)
		if dbErr != nil {
			fmt.Fprintf(w, "    %-12s CONNECT FAILED (%s)\n", "Status:", dbErr)
			db = nil
		} else if pingErr := db.Ping(); pingErr != nil {
			fmt.Fprintf(w, "    %-12s CONNECT FAILED (%s)\n", "Status:", pingErr)
			db.Close()
			db = nil
		} else {
			defer db.Close()
			s, schemaErr := upgrade.CheckSchema(db)
			if schemaErr != nil {
				fmt.Fprintf(w, "    %-12s CHECK FAILED (%s)\n", "Schema:", schemaErr)
			} else if s.Dirty {
				fmt.Fprintf(w, "    %-12s v%d (DIRTY — run: goclaw migrate force %d)\n", "Schema:", s.CurrentVersion, s.CurrentVersion-1)
			} else if s.Compatible {
				fmt.Fprintf(w, "    %-12s v%d (up to date)\n", "Schema:", s.CurrentVersion)
			} else if s.CurrentVersion > s.RequiredVersion {
				fmt.Fprintf(w, "    %-12s v%d (binary too old, requires v%d)\n", "Schema:", s.CurrentVersion, s.RequiredVersion)
			} else {
				fmt.Fprintf(w, "    %-12s v%d (upgrade needed — run: goclaw upgrade)\n", "Schema:", s.CurrentVersion)
			}

			pending, hookErr := upgrade.PendingHooks(context.Background(), db)
			if hookErr == nil && len(pending) > 0 {
				fmt.Fprintf(w, "    %-12s %d pending\n", "Data hooks:", len(pending))
			} else if hookErr == nil {
				fmt.Fprintf(w, "    %-12s all applied\n", "Data hooks:")
			}
		}
	}

	// Providers — show DB providers, plus config-only providers (env vars).
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Providers:")
	if db != nil {
		checkDBProviders(w, db)
		checkProvider(w, "Anthropic (env)", cfg.Providers.Anthropic.APIKey)
		checkProvider(w, "OpenAI (env)", cfg.Providers.OpenAI.APIKey)
		checkProvider(w, "API Route (env)", cfg.Providers.APIRoute.APIKey)
		checkProvider(w, "Requesty (env)", cfg.Providers.Requesty.APIKey)
		checkProvider(w, "OpenRouter (env)", cfg.Providers.OpenRouter.APIKey)
	} else {
		checkProvider(w, "Anthropic", cfg.Providers.Anthropic.APIKey)
		checkProvider(w, "OpenAI", cfg.Providers.OpenAI.APIKey)
		checkProvider(w, "API Route", cfg.Providers.APIRoute.APIKey)
		checkProvider(w, "Requesty", cfg.Providers.Requesty.APIKey)
		checkProvider(w, "OpenRouter", cfg.Providers.OpenRouter.APIKey)
		checkProvider(w, "Gemini", cfg.Providers.Gemini.APIKey)
		checkProvider(w, "Groq", cfg.Providers.Groq.APIKey)
		checkProvider(w, "DeepSeek", cfg.Providers.DeepSeek.APIKey)
		checkProvider(w, "Mistral", cfg.Providers.Mistral.APIKey)
		checkProvider(w, "XAI", cfg.Providers.XAI.APIKey)
	}

	// Channels — show DB channels, fallback to config channels.
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Channels:")
	if db != nil {
		checkDBChannels(w, db)
	} else {
		checkChannel(w, "Telegram", cfg.Channels.Telegram.Enabled, cfg.Channels.Telegram.Token != "")
		checkChannel(w, "Discord", cfg.Channels.Discord.Enabled, cfg.Channels.Discord.Token != "")
		checkChannel(w, "Zalo", cfg.Channels.Zalo.Enabled, cfg.Channels.Zalo.Token != "")
		checkChannel(w, "Feishu", cfg.Channels.Feishu.Enabled, cfg.Channels.Feishu.AppID != "")
		checkChannel(w, "Mattermost", cfg.Channels.Mattermost.Enabled, cfg.Channels.Mattermost.ServerURL != "" && cfg.Channels.Mattermost.BotToken != "")
		checkChannel(w, "WhatsApp", cfg.Channels.WhatsApp.Enabled, cfg.Channels.WhatsApp.Enabled)
	}

	// External tools
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  External Tools:")
	checkBinary(w, "docker")
	checkBinary(w, "curl")
	checkBinary(w, "git")

	// Workspace
	fmt.Fprintln(w)
	ws := config.ExpandHome(cfg.Agents.Defaults.Workspace)
	fmt.Fprintf(w, "  Workspace: %s", ws)
	if _, err := env.stat(ws); err != nil {
		fmt.Fprintln(w, " (NOT FOUND)")
	} else {
		fmt.Fprintln(w, " (OK)")
	}

	// Managed runtime checks (service entrypoint, binary/UI contract, runtime paths, tool resolution)
	results := runManagedRuntimeChecks(env, cfg, cfgPath)
	failures, warnings := renderManagedRuntimeChecks(w, results)
	printDoctorSummary(w, failures, warnings)
}

func printDoctorSummary(w io.Writer, failures, warnings int) {
	fmt.Fprintln(w)
	if failures == 0 && warnings == 0 {
		fmt.Fprintln(w, "Doctor check complete.")
		return
	}
	var parts []string
	if failures > 0 {
		if failures == 1 {
			parts = append(parts, "1 failure")
		} else {
			parts = append(parts, fmt.Sprintf("%d failures", failures))
		}
	}
	if warnings > 0 {
		if warnings == 1 {
			parts = append(parts, "1 warning")
		} else {
			parts = append(parts, fmt.Sprintf("%d warnings", warnings))
		}
	}
	fmt.Fprintf(w, "Doctor check complete (%s).\n", strings.Join(parts, ", "))
}

func checkProvider(w io.Writer, name, apiKey string) {
	if apiKey != "" {
		maskedKey := apiKey[:4] + strings.Repeat("*", len(apiKey)-8) + apiKey[len(apiKey)-4:]
		fmt.Fprintf(w, "    %-12s %s\n", name+":", maskedKey)
	} else {
		fmt.Fprintf(w, "    %-12s (not configured)\n", name+":")
	}
}

func checkChannel(w io.Writer, name string, enabled, hasCredentials bool) {
	status := "disabled"
	if enabled && hasCredentials {
		status = "enabled"
	} else if enabled {
		status = "enabled (missing credentials)"
	}
	fmt.Fprintf(w, "    %-12s %s\n", name+":", status)
}

func checkDBChannels(w io.Writer, db *sql.DB) {
	rows, err := db.QueryContext(context.Background(),
		"SELECT name, channel_type, enabled FROM channel_instances ORDER BY channel_type, name")
	if err != nil {
		fmt.Fprintf(w, "    (could not query channels: %s)\n", err)
		return
	}
	defer rows.Close()

	found := false
	for rows.Next() {
		var name, channelType string
		var enabled bool
		if err := rows.Scan(&name, &channelType, &enabled); err != nil {
			continue
		}
		found = true
		status := "enabled"
		if !enabled {
			status = "disabled"
		}
		label := fmt.Sprintf("%s/%s", channelType, name)
		fmt.Fprintf(w, "    %-24s %s\n", label+":", status)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(w, "    (could not read channels: %s)\n", err)
		return
	}
	if !found {
		fmt.Fprintln(w, "    (none configured in database)")
	}
}

func checkDBProviders(w io.Writer, db *sql.DB) {
	rows, err := db.QueryContext(context.Background(),
		"SELECT name, COALESCE(NULLIF(display_name, ''), name), enabled, (api_key IS NOT NULL AND api_key != '') AS has_key FROM llm_providers ORDER BY name")
	if err != nil {
		fmt.Fprintf(w, "    (could not query providers: %s)\n", err)
		return
	}
	defer rows.Close()

	found := false
	for rows.Next() {
		var name, displayName string
		var enabled, hasKey bool
		if err := rows.Scan(&name, &displayName, &enabled, &hasKey); err != nil {
			continue
		}
		found = true
		status := "enabled"
		if !enabled {
			status = "disabled"
		}
		if !hasKey {
			status += " (no API key)"
		}
		fmt.Fprintf(w, "    %-16s %s\n", displayName+":", status)
	}
	if err := rows.Err(); err != nil {
		fmt.Fprintf(w, "    (could not read providers: %s)\n", err)
		return
	}
	if !found {
		fmt.Fprintln(w, "    (none configured in database)")
	}
}

func checkBinary(w io.Writer, name string) {
	path, err := exec.LookPath(name)
	if err != nil {
		fmt.Fprintf(w, "    %-12s NOT FOUND\n", name+":")
	} else {
		fmt.Fprintf(w, "    %-12s %s\n", name+":", path)
	}
}
