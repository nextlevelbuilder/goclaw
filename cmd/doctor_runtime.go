package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/nextlevelbuilder/goclaw/internal/config"
	"github.com/nextlevelbuilder/goclaw/internal/skills"
	"github.com/nextlevelbuilder/goclaw/internal/webui"
)

type doctorStatus string

const (
	doctorPass doctorStatus = "PASS"
	doctorWarn doctorStatus = "WARN"
	doctorFail doctorStatus = "FAIL"
)

type doctorCheckResult struct {
	Name    string
	Status  doctorStatus
	Summary string
	Details []string
}

// doctorEnv holds per-invocation dependencies for managed-runtime checks.
// Always constructed fresh per runDoctor call; never stored globally.
type doctorEnv struct {
	goos               string
	homeDir            func() (string, error)
	getenv             func(string) string
	stat               func(string) (os.FileInfo, error)
	readFile           func(string) ([]byte, error)
	readDir            func(string) ([]os.DirEntry, error)
	evalSymlinks       func(string) (string, error)
	isExecutable       func(path string, info os.FileInfo, goos string) bool
	executable         func() (string, error)
	inContainer        func() bool
	isAlpine           func() bool
	processRuntimeDir  func() string
	hasEmbeddedUI      func() bool
	embeddedAssets     func() fs.FS
	convertBinaryPlist func(string) ([]byte, error)
	launchdDirs        []string
	systemdDirs        []string
	gatewayBaseURL     string
	serverOverride     string
	httpClient         *http.Client
}

func newDefaultDoctorEnv() *doctorEnv {
	return &doctorEnv{
		goos:               runtime.GOOS,
		homeDir:            os.UserHomeDir,
		getenv:             os.Getenv,
		stat:               os.Stat,
		readFile:           os.ReadFile,
		readDir:            os.ReadDir,
		evalSymlinks:       filepath.EvalSymlinks,
		isExecutable:       defaultIsExecutable,
		executable:         os.Executable,
		inContainer:        defaultInContainer,
		isAlpine:           skills.IsAlpineRuntime,
		processRuntimeDir:  skills.PackageRuntimeDir,
		hasEmbeddedUI:      webui.HasAssets,
		embeddedAssets:     webui.Assets,
		convertBinaryPlist: defaultConvertBinaryPlist,
		serverOverride:     gatewayServerOverride,
		httpClient: &http.Client{
			Timeout: 2 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

func defaultInContainer() bool {
	if config.InDocker() {
		return true
	}
	if _, err := os.Stat("/run/.containerenv"); err == nil {
		return true
	}
	return strings.TrimSpace(os.Getenv("KUBERNETES_SERVICE_HOST")) != ""
}

func defaultIsExecutable(_ string, info os.FileInfo, goos string) bool {
	if info == nil || info.IsDir() {
		return false
	}
	if goos == "windows" {
		return true
	}
	return info.Mode().Perm()&0o111 != 0
}

func (e *doctorEnv) effectiveLaunchdDirs() []string {
	if e.launchdDirs != nil {
		return e.launchdDirs
	}
	var dirs []string
	if e.homeDir != nil {
		if home, err := e.homeDir(); err == nil && home != "" {
			dirs = append(dirs, filepath.Join(home, "Library", "LaunchAgents"))
		}
	}
	dirs = append(dirs, "/Library/LaunchDaemons")
	return dirs
}

func (e *doctorEnv) effectiveSystemdDirs() []string {
	if e.systemdDirs != nil {
		return e.systemdDirs
	}
	var dirs []string
	if e.homeDir != nil {
		if home, err := e.homeDir(); err == nil && home != "" {
			dirs = append(dirs, filepath.Join(home, ".config", "systemd", "user"))
		}
	}
	dirs = append(dirs, "/etc/systemd/system")
	return dirs
}

func (e *doctorEnv) effectiveProcessRuntimeDir() string {
	if e.processRuntimeDir != nil {
		return e.processRuntimeDir()
	}
	alpine := false
	if e.isAlpine != nil {
		alpine = e.isAlpine()
	}
	return packageRuntimeDirForEnv(e.goos, alpine, e.getenv)
}

func runManagedRuntimeChecks(env *doctorEnv, cfg *config.Config, cfgPath string) []doctorCheckResult {
	if env == nil {
		env = newDefaultDoctorEnv()
	}
	checkA, services := checkManagedServiceEntrypoint(env)
	checkB := checkBinaryUIContract(env, cfg)
	checkC := checkRuntimePathAssumptions(env, cfg, cfgPath, services)
	checkD := checkManagedRuntimeTools(env, services)
	return []doctorCheckResult{checkA, checkB, checkC, checkD}
}

func renderManagedRuntimeChecks(w io.Writer, results []doctorCheckResult) (failures, warnings int) {
	fmt.Fprintln(w)
	fmt.Fprintln(w, "  Managed Runtime:")
	for _, r := range results {
		switch r.Status {
		case doctorFail:
			failures++
		case doctorWarn:
			warnings++
		}
		fmt.Fprintf(w, "    [%-4s] %-20s %s\n", r.Status, r.Name+":", r.Summary)
		for _, detail := range r.Details {
			fmt.Fprintf(w, "           - %s\n", detail)
		}
	}
	return failures, warnings
}

// ---------------------------------------------------------------------------
// Check A: Managed Service Entrypoint (macOS LaunchAgent / Linux systemd)
// ---------------------------------------------------------------------------

var retiredStartupScripts = map[string]struct{}{
	"start-goclaw.sh": {},
	"start_goclaw.sh": {},
	"run-goclaw.sh":   {},
	"run_goclaw.sh":   {},
}

func isRetiredStartupScript(p string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")))
	_, ok := retiredStartupScripts[base]
	return ok
}

func containsRetiredStartupScript(cmdLine string) string {
	lower := strings.ToLower(cmdLine)
	// Check in deterministic order.
	for _, name := range []string{"start-goclaw.sh", "start_goclaw.sh", "run-goclaw.sh", "run_goclaw.sh"} {
		if strings.Contains(lower, name) {
			return name
		}
	}
	return ""
}

func checkManagedServiceEntrypoint(env *doctorEnv) (doctorCheckResult, []managedServiceSpec) {
	res := doctorCheckResult{
		Name:   "Service Entrypoint",
		Status: doctorPass,
	}

	if env.inContainer() {
		res.Summary = "skipped (containerized runtime)"
		return res, nil
	}

	if env.goos != "darwin" && env.goos != "linux" {
		res.Summary = fmt.Sprintf("skipped (no launchd/systemd service manager on %s)", env.goos)
		return res, nil
	}

	services := discoverManagedServices(env)
	if len(services) == 0 {
		if env.goos == "darwin" {
			res.Summary = "no macOS LaunchAgent/LaunchDaemon found (not launchd-managed)"
		} else {
			res.Summary = "no systemd gateway service unit found"
		}
		return res, nil
	}

	failCount := 0
	warnCount := 0
	var names []string

	for _, svc := range services {
		names = append(names, svc.Name)
		if svc.ParseErr != nil {
			warnCount++
			res.Details = append(res.Details, fmt.Sprintf("%s: could not parse service definition (%v)", svc.Path, svc.ParseErr))
			continue
		}
		for _, notice := range svc.EnvFileNotices {
			res.Details = append(res.Details, fmt.Sprintf("%s: %s", svc.Path, notice))
		}
		if svc.Disabled {
			res.Details = append(res.Details, fmt.Sprintf("%s: service is marked Disabled=true (entrypoint check skipped)", svc.Path))
			continue
		}

		// Validate WorkingDirectory when specified.
		if svc.WorkingDirectory != "" {
			if info, err := env.stat(svc.WorkingDirectory); err != nil || !info.IsDir() {
				failCount++
				res.Details = append(res.Details, fmt.Sprintf("%s: WorkingDirectory %q does not exist", svc.Path, svc.WorkingDirectory))
			}
		}

		entry := strings.TrimSpace(svc.Program)
		if entry == "" && len(svc.ProgramArguments) > 0 {
			entry = strings.TrimSpace(svc.ProgramArguments[0])
		}
		if entry == "" {
			failCount++
			res.Details = append(res.Details, fmt.Sprintf("%s: missing Program and ProgramArguments", svc.Path))
			continue
		}

		resolvedEntry, resolveErr := resolveServiceEntryPath(env, svc, entry)
		if resolveErr != nil {
			failCount++
			if isRetiredStartupScript(entry) {
				res.Details = append(res.Details, fmt.Sprintf("%s: %v (retired startup script; update service to run the goclaw binary directly after 'goclaw onboard' with .env.local / EnvironmentVariables)", svc.Path, resolveErr))
			} else {
				res.Details = append(res.Details, fmt.Sprintf("%s: %v", svc.Path, resolveErr))
			}
			continue
		}

		info, err := env.stat(resolvedEntry)
		if err != nil {
			failCount++
			if isRetiredStartupScript(resolvedEntry) {
				res.Details = append(res.Details, fmt.Sprintf("%s: entrypoint %q does not exist (retired startup script; current startup contract is 'goclaw onboard' then 'source .env.local && ./goclaw' or invoking the goclaw binary directly)", svc.Path, resolvedEntry))
			} else {
				res.Details = append(res.Details, fmt.Sprintf("%s: entrypoint %q does not exist (stale service configuration)", svc.Path, resolvedEntry))
			}
			continue
		}
		if !env.isExecutable(resolvedEntry, info, env.goos) {
			failCount++
			res.Details = append(res.Details, fmt.Sprintf("%s: entrypoint %q is not an executable file", svc.Path, resolvedEntry))
			continue
		}

		if isRetiredStartupScript(resolvedEntry) {
			warnCount++
			res.Details = append(res.Details, fmt.Sprintf("%s: entrypoint %q uses a retired startup script; update service to invoke the goclaw binary directly (current contract: 'goclaw onboard' then 'source .env.local && ./goclaw')", svc.Path, resolvedEntry))
		}

		// Inspect shell / env wrapper arguments if present.
		wFails, wWarns, wDetails := inspectServiceWrapperArgs(env, svc, resolvedEntry)
		failCount += wFails
		warnCount += wWarns
		res.Details = append(res.Details, wDetails...)

		// Detect drift between the service binary and the currently invoked CLI binary.
		if isGoClawBinaryPath(resolvedEntry) && env.executable != nil {
			if curExe, exeErr := env.executable(); exeErr == nil && isInstalledGoClawBinary(curExe) {
				if !sameResolvedPath(env, resolvedEntry, curExe) {
					warnCount++
					res.Details = append(res.Details, fmt.Sprintf("%s: service executes %q, which differs from current CLI binary %q (verify the managed service binary was upgraded)", svc.Path, resolvedEntry, curExe))
				}
			}
		}
	}

	switch {
	case failCount > 0:
		res.Status = doctorFail
		if warnCount > 0 {
			res.Summary = fmt.Sprintf("%d entrypoint failure(s), %d warning(s) across %d service(s)", failCount, warnCount, len(services))
		} else {
			res.Summary = fmt.Sprintf("%d stale/broken service entrypoint issue(s) found", failCount)
		}
	case warnCount > 0:
		res.Status = doctorWarn
		res.Summary = fmt.Sprintf("%d managed service warning(s) found", warnCount)
	default:
		res.Status = doctorPass
		res.Summary = fmt.Sprintf("%d managed service(s) verified (%s)", len(services), strings.Join(names, ", "))
	}

	return res, services
}

func resolveServiceEntryPath(env *doctorEnv, svc managedServiceSpec, entry string) (string, error) {
	if isAbsPathForOS(entry, env.goos) {
		return entry, nil
	}
	if strings.ContainsAny(entry, `/\`) {
		if svc.WorkingDirectory == "" {
			return "", fmt.Errorf("relative entrypoint %q has no WorkingDirectory", entry)
		}
		return joinPathForOS(svc.WorkingDirectory, entry, env.goos), nil
	}
	// Bare command name: look up in the service's effective PATH.
	svcPATH, _ := serviceEffectivePATH(svc)
	if found, ok := lookPathInPathList(entry, svcPATH, env); ok {
		return found, nil
	}
	return "", fmt.Errorf("entrypoint %q not found in service PATH", entry)
}

func inspectServiceWrapperArgs(env *doctorEnv, svc managedServiceSpec, resolvedEntry string) (fails, warns int, details []string) {
	args := svc.ProgramArguments
	if len(args) < 2 {
		return 0, 0, nil
	}

	idx := 1
	shellBase := strings.ToLower(path.Base(strings.ReplaceAll(resolvedEntry, "\\", "/")))

	// Unwrap `/usr/bin/env [-S] [VAR=VAL ...] <shell> ...`
	if shellBase == "env" {
		for idx < len(args) {
			tok := args[idx]
			if tok == "--" {
				idx++
				break
			}
			if strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
				idx++
				continue
			}
			break
		}
		if idx >= len(args) {
			return 0, 0, nil
		}
		shellBase = strings.ToLower(path.Base(strings.ReplaceAll(args[idx], "\\", "/")))
		idx++
	}

	switch shellBase {
	case "sh", "bash", "zsh", "dash", "ksh":
	default:
		return 0, 0, nil
	}

	for idx < len(args) {
		arg := args[idx]
		if arg == "--" {
			idx++
			break
		}
		if strings.HasPrefix(arg, "-") && len(arg) > 1 {
			flags := arg[1:]
			// Check for -c or clustered short flags containing 'c' (e.g. -lc, -ec).
			if !strings.HasPrefix(flags, "-") && strings.ContainsRune(flags, 'c') {
				if idx+1 < len(args) {
					cmdStr := args[idx+1]
					if retired := containsRetiredStartupScript(cmdStr); retired != "" {
						warns++
						details = append(details, fmt.Sprintf("%s: shell command references retired startup script %q; update service to invoke goclaw directly with .env.local / EnvironmentVariables", svc.Path, retired))
					}
				}
				return fails, warns, details
			}
			idx++
			continue
		}

		// Positional script path passed to shell (e.g. `/bin/bash /path/to/start-goclaw.sh`).
		scriptPath := arg
		if !isAbsPathForOS(scriptPath, env.goos) {
			if svc.WorkingDirectory == "" {
				warns++
				details = append(details, fmt.Sprintf("%s: shell wrapper references relative script %q without WorkingDirectory", svc.Path, scriptPath))
				return fails, warns, details
			}
			scriptPath = joinPathForOS(svc.WorkingDirectory, scriptPath, env.goos)
		}
		if info, err := env.stat(scriptPath); err != nil || info.IsDir() {
			fails++
			if isRetiredStartupScript(scriptPath) {
				details = append(details, fmt.Sprintf("%s: referenced startup script %q does not exist (retired startup script; invoke goclaw binary directly)", svc.Path, scriptPath))
			} else {
				details = append(details, fmt.Sprintf("%s: referenced script %q does not exist", svc.Path, scriptPath))
			}
		} else if isRetiredStartupScript(scriptPath) {
			warns++
			details = append(details, fmt.Sprintf("%s: shell wrapper executes retired startup script %q; update service to invoke goclaw directly", svc.Path, scriptPath))
		}
		return fails, warns, details
	}

	return fails, warns, details
}

func isGoClawBinaryPath(p string) bool {
	base := strings.ToLower(path.Base(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/")))
	return base == "goclaw" || base == "goclaw.exe"
}

func isInstalledGoClawBinary(p string) bool {
	if !isGoClawBinaryPath(p) {
		return false
	}
	norm := strings.ToLower(strings.ReplaceAll(p, "\\", "/"))
	// Ignore ephemeral `go run` / `go test` build cache binaries.
	return !strings.Contains(norm, "/go-build") && !strings.Contains(norm, ".test")
}

// ---------------------------------------------------------------------------
// Check B: Binary / Web UI Build Contract
// ---------------------------------------------------------------------------

func checkBinaryUIContract(env *doctorEnv, cfg *config.Config) doctorCheckResult {
	res := doctorCheckResult{
		Name: "Binary / Web UI",
	}

	hasTag := env.hasEmbeddedUI != nil && env.hasEmbeddedUI()
	if !hasTag {
		res.Status = doctorWarn
		res.Summary = "backend-only build (no embedded Web UI assets)"
		res.Details = append(res.Details,
			"Built without -tags embedui; '/' serves minimal JSON and UI routes (/index.html, /app, /ui) return 404.",
			"Rebuild with 'make build-full' (or 'go build -tags embedui') or install an official release binary if local Web UI is expected; ignore if serving UI separately (e.g. Nginx).",
		)
	} else {
		var fsys fs.FS
		if env.embeddedAssets != nil {
			fsys = env.embeddedAssets()
		}
		if fsys == nil {
			res.Status = doctorFail
			res.Summary = "embedui build tag enabled, but embedded asset filesystem is nil"
			res.Details = append(res.Details, "Rebuild with 'make build-full' so ui/web/dist is embedded into internal/webui/dist.")
		} else if info, err := fs.Stat(fsys, "index.html"); err != nil || info.IsDir() || info.Size() == 0 {
			res.Status = doctorFail
			res.Summary = "embedui build tag enabled, but embedded index.html is missing or empty"
			res.Details = append(res.Details, "internal/webui/dist was empty or incomplete at build time; rebuild with 'make build-full'.")
		} else {
			res.Status = doctorPass
			res.Summary = "full build with embedded Web UI (index.html present)"
		}
	}

	// Optional live probe when a local/configured GoClaw gateway is already running.
	baseURL := strings.TrimSpace(env.gatewayBaseURL)
	if baseURL == "" {
		baseURL = resolveGatewayBaseURLFromConfig(cfg, env.serverOverride, env.getenv)
	}
	if baseURL != "" && env.httpClient != nil {
		probeLiveGatewayUI(env, baseURL, &res)
	}

	return res
}

func probeLiveGatewayUI(env *doctorEnv, baseURL string, res *doctorCheckResult) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()

	// Step 1: Verify the listener is actually a GoClaw gateway via GET /health.
	healthReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/health", nil)
	if err != nil {
		return
	}
	healthResp, err := env.httpClient.Do(healthReq)
	if err != nil {
		res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s): not reachable (skipped)", baseURL))
		return
	}
	healthBody, _ := io.ReadAll(io.LimitReader(healthResp.Body, 4096))
	healthResp.Body.Close()

	if healthResp.StatusCode != http.StatusOK || !isGoClawHealthResponse(healthBody) {
		res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s): /health did not identify GoClaw (HTTP %d, skipped UI probe)", baseURL, healthResp.StatusCode))
		return
	}

	// Step 2: Probe GET / to confirm whether the running process serves HTML UI.
	rootReq, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/", nil)
	if err != nil {
		return
	}
	rootResp, err := env.httpClient.Do(rootReq)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(rootResp.Body, 4096))
	rootResp.Body.Close()

	mediaType := parseContentMediaType(rootResp.Header.Get("Content-Type"))
	displayType := mediaType
	if displayType == "" {
		displayType = "no Content-Type"
	}

	switch {
	case rootResp.StatusCode == http.StatusOK && mediaType == "text/html":
		res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s/): serving Web UI (HTTP 200, text/html)", baseURL))
	case rootResp.StatusCode == http.StatusNotFound || (rootResp.StatusCode == http.StatusOK && mediaType == "application/json"):
		if res.Status == doctorPass {
			res.Status = doctorFail
			res.Summary = "running gateway is not serving Web UI despite embedui binary"
			res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s/) returned HTTP %d (%s) instead of text/html — running process may be a stale backend-only binary; restart the service or check its entrypoint", baseURL, rootResp.StatusCode, displayType))
		} else {
			res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s/) returned HTTP %d (%s) — confirms no Web UI is being served", baseURL, rootResp.StatusCode, displayType))
		}
	default:
		res.Details = append(res.Details, fmt.Sprintf("Live gateway (%s/) returned HTTP %d (%s)", baseURL, rootResp.StatusCode, displayType))
	}
}

func isGoClawHealthResponse(body []byte) bool {
	var payload struct {
		Status   string `json:"status"`
		Protocol int    `json:"protocol"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return false
	}
	return payload.Status == "ok" && payload.Protocol > 0
}

func parseContentMediaType(headerVal string) string {
	headerVal = strings.TrimSpace(headerVal)
	if headerVal == "" {
		return ""
	}
	mediaType, _, err := mime.ParseMediaType(headerVal)
	if err != nil {
		return strings.ToLower(headerVal)
	}
	return strings.ToLower(mediaType)
}

// ---------------------------------------------------------------------------
// Check C: Runtime Path Assumptions (Non-Container Detection)
// ---------------------------------------------------------------------------

func isContainerAppPath(p string) bool {
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	cleaned := path.Clean(normalized)
	return cleaned == "/app" || strings.HasPrefix(cleaned, "/app/")
}

func checkRuntimePathAssumptions(env *doctorEnv, cfg *config.Config, cfgPath string, services []managedServiceSpec) doctorCheckResult {
	res := doctorCheckResult{
		Name: "Runtime Paths",
	}

	if env.inContainer() {
		res.Status = doctorPass
		res.Summary = "containerized runtime detected; /app/* paths are expected"
		return res
	}

	seen := make(map[string]struct{})
	var issues []string
	addIssue := func(msg string) {
		if _, ok := seen[msg]; ok {
			return
		}
		seen[msg] = struct{}{}
		issues = append(issues, msg)
	}

	// 1. Config path & loaded config fields.
	if isContainerAppPath(cfgPath) {
		addIssue(fmt.Sprintf("config path points to container path %q", cfgPath))
	}
	if cfg != nil {
		checkCfgPath := func(label, raw string) {
			if raw == "" {
				return
			}
			expanded := config.ExpandHome(raw)
			if isContainerAppPath(expanded) {
				addIssue(fmt.Sprintf("%s points to container path %q", label, expanded))
			}
		}
		checkCfgPath("config data_dir", cfg.DataDir)
		checkCfgPath("config agents.defaults.workspace", cfg.Agents.Defaults.Workspace)
		checkCfgPath("config database.sqlite_path", cfg.Database.SQLitePath)
		checkCfgPath("config tailscale.state_dir", cfg.Tailscale.StateDir)

		if len(cfg.Agents.List) > 0 {
			agentKeys := make([]string, 0, len(cfg.Agents.List))
			for k := range cfg.Agents.List {
				agentKeys = append(agentKeys, k)
			}
			sort.Strings(agentKeys)
			for _, k := range agentKeys {
				checkCfgPath(fmt.Sprintf("config agents.list.%s.workspace", k), cfg.Agents.List[k].Workspace)
			}
		}
	}

	// 2. Process environment variables.
	for _, key := range doctorSinglePathEnvKeys {
		val := strings.TrimSpace(env.getenv(key))
		if isContainerAppPath(val) {
			addIssue(fmt.Sprintf("env %s points to container path %q", key, val))
		}
	}
	for _, key := range doctorPathListEnvKeys {
		val := strings.TrimSpace(env.getenv(key))
		for _, item := range splitPathList(val, env.goos) {
			if isContainerAppPath(item) {
				addIssue(fmt.Sprintf("env %s contains container path %q", key, item))
			}
		}
	}

	// 3. Process effective package runtime dir.
	procRTDir := env.effectiveProcessRuntimeDir()
	procHasExplicitRT := strings.TrimSpace(env.getenv("RUNTIME_DIR")) != "" || strings.TrimSpace(env.getenv("GOCLAW_DATA_DIR")) != ""
	if isContainerAppPath(procRTDir) && !procHasExplicitRT {
		addIssue(fmt.Sprintf("effective runtime package dir defaults to container path %q (set GOCLAW_DATA_DIR or RUNTIME_DIR to a writable local directory)", procRTDir))
	} else if env.goos == "darwin" && !procHasExplicitRT && procRTDir == "/var/lib/goclaw/data/.runtime" {
		if _, err := env.stat(procRTDir); err != nil {
			addIssue(fmt.Sprintf("effective runtime package dir defaults to Linux path %q which does not exist on macOS (set GOCLAW_DATA_DIR or RUNTIME_DIR, e.g. ~/.goclaw/data)", procRTDir))
		}
	}

	// 4. Discovered managed service environments (each evaluated with its own env, not shell env).
	alpine := env.isAlpine != nil && env.isAlpine()
	for _, svc := range services {
		if svc.ParseErr != nil || svc.Disabled {
			continue
		}
		if isContainerAppPath(svc.WorkingDirectory) {
			addIssue(fmt.Sprintf("%s: WorkingDirectory points to container path %q", svc.Name, svc.WorkingDirectory))
		}
		for _, key := range doctorSinglePathEnvKeys {
			if val := strings.TrimSpace(svc.Env[key]); isContainerAppPath(val) {
				addIssue(fmt.Sprintf("%s: env %s points to container path %q", svc.Name, key, val))
			}
		}
		for _, key := range doctorPathListEnvKeys {
			for _, item := range splitPathList(svc.Env[key], env.goos) {
				if isContainerAppPath(item) {
					addIssue(fmt.Sprintf("%s: env %s contains container path %q", svc.Name, key, item))
				}
			}
		}

		svcGetenv := func(k string) string { return svc.Env[k] }
		svcHasExplicitRT := strings.TrimSpace(svc.Env["RUNTIME_DIR"]) != "" || strings.TrimSpace(svc.Env["GOCLAW_DATA_DIR"]) != ""
		svcRTDir := packageRuntimeDirForEnv(env.goos, alpine, svcGetenv)
		if isContainerAppPath(svcRTDir) && !svcHasExplicitRT {
			addIssue(fmt.Sprintf("%s: effective runtime package dir defaults to container path %q", svc.Name, svcRTDir))
		} else if env.goos == "darwin" && !svcHasExplicitRT && svcRTDir == "/var/lib/goclaw/data/.runtime" {
			if _, err := env.stat(svcRTDir); err != nil {
				addIssue(fmt.Sprintf("%s: effective runtime package dir falls back to Linux path %q (set GOCLAW_DATA_DIR or RUNTIME_DIR in service EnvironmentVariables)", svc.Name, svcRTDir))
			}
		}
	}

	if len(issues) > 0 {
		res.Status = doctorWarn
		res.Summary = fmt.Sprintf("%d container/non-local runtime path issue(s) on non-container %s host", len(issues), env.goos)
		res.Details = append(issues, "Override container paths via GOCLAW_DATA_DIR, GOCLAW_WORKSPACE, and RUNTIME_DIR in .env.local or your service definition.")
		return res
	}

	res.Status = doctorPass
	res.Summary = "local runtime paths look consistent (no /app/* container defaults)"
	return res
}

// ---------------------------------------------------------------------------
// Check D: Managed-Runtime Tool Resolution (Service PATH vs Shell PATH)
// ---------------------------------------------------------------------------

func checkManagedRuntimeTools(env *doctorEnv, services []managedServiceSpec) doctorCheckResult {
	res := doctorCheckResult{
		Name: "Runtime Tools",
	}

	criticalTools := []string{"python3", "pip3"}
	allTools := []string{"python3", "pip3", "node", "npm"}

	shellPATH := env.getenv("PATH")
	shellResolved := make(map[string]string, len(allTools))
	for _, tool := range allTools {
		if p, ok := lookPathInPathList(tool, shellPATH, env); ok {
			shellResolved[tool] = p
		}
	}

	var warnings []string
	var activeServices []managedServiceSpec
	for _, svc := range services {
		if svc.ParseErr == nil && !svc.Disabled {
			activeServices = append(activeServices, svc)
		}
	}

	// Check critical tools in shell PATH.
	for _, tool := range criticalTools {
		if shellResolved[tool] == "" {
			warnings = append(warnings, fmt.Sprintf("%s not found in shell PATH (required for Python skill dependencies)", tool))
		}
	}

	// Check python3/pip3 interpreter pairing in shell PATH.
	if shellResolved["python3"] != "" && shellResolved["pip3"] != "" {
		if w := checkPythonPipPairing(env, "shell", shellResolved["python3"], shellResolved["pip3"]); w != "" {
			warnings = append(warnings, w)
		}
	}

	// Compare each active managed service's effective PATH against shell PATH.
	alpine := env.isAlpine != nil && env.isAlpine()
	serviceMismatches := false
	for _, svc := range activeServices {
		svcPATH, pathSource := serviceEffectivePATH(svc)
		svcResolved := make(map[string]string, len(allTools))

		for _, tool := range allTools {
			if p, ok := lookPathInPathList(tool, svcPATH, env); ok {
				svcResolved[tool] = p
			}
			shBin := shellResolved[tool]
			svBin := svcResolved[tool]
			if shBin == "" && svBin == "" {
				continue
			}
			if shBin == "" || svBin == "" || !sameResolvedPath(env, svBin, shBin) {
				serviceMismatches = true
				warnings = append(warnings, fmt.Sprintf("%s mismatch: service resolves %s (%s) vs shell %s",
					tool, formatResolvedTool(svBin), pathSource, formatResolvedTool(shBin)))
			}
		}

		// Check python3/pip3 pairing inside the service PATH if distinct from shell.
		if svcResolved["python3"] != "" && svcResolved["pip3"] != "" {
			if svcResolved["python3"] != shellResolved["python3"] || svcResolved["pip3"] != shellResolved["pip3"] {
				if w := checkPythonPipPairing(env, svc.Name, svcResolved["python3"], svcResolved["pip3"]); w != "" {
					serviceMismatches = true
					warnings = append(warnings, w)
				}
			}
		}

		// Flag macOS LaunchAgent omitting EnvironmentVariables.PATH when shell PATH has extra existing tool dirs.
		if svc.Kind == serviceKindLaunchd && !svc.HasExplicitPATH {
			extraDirs := extraExistingPathDirs(shellPATH, launchdDefaultPATH, env)
			if len(extraDirs) > 0 {
				serviceMismatches = true
				preview := extraDirs
				if len(preview) > 4 {
					preview = append(append([]string(nil), extraDirs[:4]...), fmt.Sprintf("+%d more", len(extraDirs)-4))
				}
				warnings = append(warnings, fmt.Sprintf("%s omits EnvironmentVariables.PATH; launchd defaults to %s and will miss tools in %s",
					svc.Name, launchdDefaultPATH, strings.Join(preview, ", ")))
			}
		}

		// Verify existing service-scoped runtime bin dirs are included in service PATH.
		svcGetenv := func(k string) string { return svc.Env[k] }
		for _, rtBin := range runtimeExecDirsForEnv(env.goos, alpine, svcGetenv) {
			if info, err := env.stat(rtBin); err == nil && info.IsDir() {
				if !pathListContainsDir(svcPATH, rtBin, env.goos) {
					serviceMismatches = true
					warnings = append(warnings, fmt.Sprintf("%s PATH omits existing runtime bin dir %q", svc.Name, rtBin))
				}
			}
		}
	}

	if len(warnings) > 0 {
		res.Status = doctorWarn
		res.Summary = fmt.Sprintf("%d runtime tool/PATH issue(s) detected", len(warnings))
		res.Details = warnings
		if serviceMismatches {
			res.Details = append(res.Details, "Align EnvironmentVariables.PATH in your LaunchAgent plist (or systemd Environment=PATH) with your shell PATH and restart the service.")
		}
		return res
	}

	res.Status = doctorPass
	summary := fmt.Sprintf("python3 (%s), pip3 (%s)", shellResolved["python3"], shellResolved["pip3"])
	if len(activeServices) > 0 {
		summary += fmt.Sprintf(" — aligned across %d managed service(s)", len(activeServices))
	}
	res.Summary = summary
	return res
}

func serviceEffectivePATH(svc managedServiceSpec) (pathVal, source string) {
	if svc.HasExplicitPATH {
		if svc.Kind == serviceKindLaunchd {
			return svc.Env["PATH"], svc.Name + " EnvironmentVariables.PATH"
		}
		return svc.Env["PATH"], svc.Name + " Environment=PATH"
	}
	if svc.Kind == serviceKindLaunchd {
		return launchdDefaultPATH, svc.Name + " launchd default PATH"
	}
	return systemdDefaultPATH, svc.Name + " systemd default PATH"
}

func formatResolvedTool(p string) string {
	if p == "" {
		return "NOT FOUND"
	}
	return p
}

// checkPythonPipPairing detects when python3 and pip3 come from different
// installations (e.g. Homebrew python3 + macOS /usr/bin/pip3 Mach-O stub or
// mismatched shebang).
func checkPythonPipPairing(env *doctorEnv, scope, pyPath, pipPath string) string {
	if pathDirForOS(pyPath, env.goos) == pathDirForOS(pipPath, env.goos) {
		return ""
	}
	// Read the first line of pip3 to inspect its shebang if it is a script.
	if env.readFile != nil {
		if data, err := env.readFile(pipPath); err == nil {
			shebang, ok := parseShebangInterpreter(data)
			if ok {
				if shebang.usesEnvPython3 {
					return ""
				}
				if shebang.interpreter != "" && sameResolvedPath(env, shebang.interpreter, pyPath) {
					return ""
				}
				if shebang.interpreter != "" {
					return fmt.Sprintf("%s python3 (%s) and pip3 (%s, shebang %s) target different Python interpreters", scope, pyPath, pipPath, shebang.interpreter)
				}
			}
		}
	}
	// Different directories and pip3 has no matching shebang (e.g. macOS /usr/bin/pip3 Mach-O stub).
	return fmt.Sprintf("%s python3 (%s) and pip3 (%s) resolve from different directories; pip installs may target a different Python interpreter", scope, pyPath, pipPath)
}

type shebangInfo struct {
	interpreter    string
	usesEnvPython3 bool
}

func parseShebangInterpreter(data []byte) (shebangInfo, bool) {
	if !bytes.HasPrefix(data, []byte("#!")) {
		return shebangInfo{}, false
	}
	scanner := bufio.NewScanner(bytes.NewReader(data))
	if !scanner.Scan() {
		return shebangInfo{}, false
	}
	line := strings.TrimSpace(strings.TrimPrefix(scanner.Text(), "#!"))
	fields := strings.Fields(line)
	if len(fields) == 0 {
		return shebangInfo{}, false
	}
	firstBase := strings.ToLower(path.Base(strings.ReplaceAll(fields[0], "\\", "/")))
	if firstBase == "env" {
		for _, tok := range fields[1:] {
			if strings.HasPrefix(tok, "-") || strings.Contains(tok, "=") {
				continue
			}
			lower := strings.ToLower(tok)
			if strings.HasPrefix(lower, "python3") || lower == "python" {
				return shebangInfo{usesEnvPython3: true}, true
			}
			return shebangInfo{interpreter: tok}, true
		}
		return shebangInfo{}, false
	}
	return shebangInfo{interpreter: fields[0]}, true
}

// ---------------------------------------------------------------------------
// Cross-platform pure path / PATH helpers
// ---------------------------------------------------------------------------

func splitPathList(val, goos string) []string {
	if strings.TrimSpace(val) == "" {
		return nil
	}
	sep := ":"
	if goos == "windows" {
		sep = ";"
	}
	raw := strings.Split(val, sep)
	out := make([]string, 0, len(raw))
	for _, item := range raw {
		item = strings.TrimSpace(item)
		if item != "" {
			out = append(out, item)
		}
	}
	return out
}

func isAbsPathForOS(p, goos string) bool {
	if p == "" {
		return false
	}
	if goos == "windows" {
		if len(p) >= 3 && ((p[0] >= 'a' && p[0] <= 'z') || (p[0] >= 'A' && p[0] <= 'Z')) && p[1] == ':' && (p[2] == '\\' || p[2] == '/') {
			return true
		}
		return strings.HasPrefix(p, `\\`) || strings.HasPrefix(p, "/")
	}
	return strings.HasPrefix(p, "/")
}

func joinPathForOS(base, elem, goos string) string {
	if goos == "windows" {
		if strings.Contains(base, `\`) && !strings.Contains(base, "/") {
			return strings.TrimRight(base, `\`) + `\` + strings.TrimLeft(elem, `\`)
		}
	}
	if runtime.GOOS == goos {
		return filepath.Join(base, elem)
	}
	return path.Join(strings.ReplaceAll(base, `\`, "/"), strings.ReplaceAll(elem, `\`, "/"))
}

func pathDirForOS(p, goos string) string {
	if runtime.GOOS == goos {
		return filepath.Clean(filepath.Dir(p))
	}
	return path.Dir(strings.ReplaceAll(p, `\`, "/"))
}

func lookPathInPathList(bin, pathEnv string, env *doctorEnv) (string, bool) {
	if strings.TrimSpace(bin) == "" || strings.TrimSpace(pathEnv) == "" {
		return "", false
	}
	candidates := []string{bin}
	if env.goos == "windows" && !strings.Contains(bin, ".") {
		exts := splitPathList(env.getenv("PATHEXT"), "windows")
		if len(exts) == 0 {
			exts = []string{".EXE", ".CMD", ".BAT", ".COM"}
		}
		candidates = make([]string, 0, len(exts)+1)
		candidates = append(candidates, bin)
		for _, ext := range exts {
			candidates = append(candidates, bin+ext, bin+strings.ToLower(ext))
		}
	}

	for _, dir := range splitPathList(pathEnv, env.goos) {
		for _, name := range candidates {
			full := joinPathForOS(dir, name, env.goos)
			info, err := env.stat(full)
			if err != nil {
				continue
			}
			if env.isExecutable(full, info, env.goos) {
				return full, true
			}
		}
	}
	return "", false
}

func sameResolvedPath(env *doctorEnv, a, b string) bool {
	if cleanPathForOS(a, env.goos) == cleanPathForOS(b, env.goos) {
		return true
	}
	if env.evalSymlinks == nil {
		return false
	}
	ra, errA := env.evalSymlinks(a)
	rb, errB := env.evalSymlinks(b)
	if errA != nil {
		ra = a
	}
	if errB != nil {
		rb = b
	}
	return cleanPathForOS(ra, env.goos) == cleanPathForOS(rb, env.goos)
}

func cleanPathForOS(p, goos string) string {
	if runtime.GOOS == goos {
		return filepath.Clean(p)
	}
	return path.Clean(strings.ReplaceAll(p, `\`, "/"))
}

func pathListContainsDir(pathEnv, targetDir, goos string) bool {
	want := cleanPathForOS(targetDir, goos)
	for _, dir := range splitPathList(pathEnv, goos) {
		if cleanPathForOS(dir, goos) == want {
			return true
		}
	}
	return false
}

func extraExistingPathDirs(shellPATH, basePATH string, env *doctorEnv) []string {
	baseSet := make(map[string]struct{})
	for _, d := range splitPathList(basePATH, env.goos) {
		baseSet[cleanPathForOS(d, env.goos)] = struct{}{}
	}
	seen := make(map[string]struct{})
	var extra []string
	for _, d := range splitPathList(shellPATH, env.goos) {
		cleaned := cleanPathForOS(d, env.goos)
		if _, inBase := baseSet[cleaned]; inBase {
			continue
		}
		if _, dup := seen[cleaned]; dup {
			continue
		}
		seen[cleaned] = struct{}{}
		if info, err := env.stat(d); err == nil && info.IsDir() {
			extra = append(extra, d)
		}
	}
	return extra
}

// packageRuntimeDirForEnv mirrors internal/skills.PackageRuntimeDir for an
// arbitrary (goos, isAlpine, getenv) tuple so managed-service and cross-OS
// checks stay isolated from the host process environment.
func packageRuntimeDirForEnv(goos string, isAlpine bool, getenv func(string) string) string {
	if getenv != nil {
		if v := strings.TrimSpace(getenv("RUNTIME_DIR")); v != "" {
			return v
		}
		if v := strings.TrimSpace(getenv("GOCLAW_DATA_DIR")); v != "" {
			return joinPathForOS(v, ".runtime", goos)
		}
	}
	if goos != "windows" && !isAlpine {
		return "/var/lib/goclaw/data/.runtime"
	}
	return joinPathForOS("/app/data", ".runtime", goos)
}

func runtimeExecDirsForEnv(goos string, isAlpine bool, getenv func(string) string) []string {
	rtDir := packageRuntimeDirForEnv(goos, isAlpine, getenv)
	npmPrefix := ""
	if getenv != nil {
		npmPrefix = strings.TrimSpace(getenv("NPM_CONFIG_PREFIX"))
	}
	if npmPrefix == "" {
		npmPrefix = joinPathForOS(rtDir, "npm-global", goos)
	}
	npmBin := npmPrefix
	if goos != "windows" {
		npmBin = joinPathForOS(npmPrefix, "bin", goos)
	}
	pipBin := joinPathForOS(joinPathForOS(rtDir, "pip", goos), "bin", goos)
	raw := []string{
		joinPathForOS(rtDir, "bin", goos),
		npmBin,
		pipBin,
	}
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, p := range raw {
		if p == "" {
			continue
		}
		if _, ok := seen[p]; ok {
			continue
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	return out
}
