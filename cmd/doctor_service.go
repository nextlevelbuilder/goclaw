package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type serviceKind string

const (
	serviceKindLaunchd serviceKind = "launchd"
	serviceKindSystemd serviceKind = "systemd"
)

const (
	launchdDefaultPATH = "/usr/bin:/bin:/usr/sbin:/sbin"
	systemdDefaultPATH = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
)

// managedServiceSpec describes a discovered OS-managed service definition
// (macOS LaunchAgent/LaunchDaemon plist or Linux systemd service unit).
// Env strictly retains only non-secret path/runtime variables from
// allowedServiceEnvKeys — credentials and tokens are never extracted.
type managedServiceSpec struct {
	Kind             serviceKind
	Name             string
	Path             string
	Label            string
	Program          string
	ProgramArguments []string
	WorkingDirectory string
	Env              map[string]string
	HasExplicitPATH  bool
	EnvFileNotices   []string
	Disabled         bool
	ParseErr         error
}

// doctorSinglePathEnvKeys are non-secret single-path environment variables
// inspected for container-path assumptions (Check C) and service parsing.
var doctorSinglePathEnvKeys = []string{
	"GOCLAW_CONFIG",
	"GOCLAW_WORKSPACE",
	"GOCLAW_DATA_DIR",
	"GOCLAW_SKILLS_DIR",
	"GOCLAW_MIGRATIONS_DIR",
	"GOCLAW_BUILTIN_SKILLS_DIR",
	"GOCLAW_BUNDLED_SKILLS_DIR",
	"GOCLAW_SQLITE_PATH",
	"GOCLAW_TSNET_DIR",
	"GOCLAW_CLAUDE_CLI_WORK_DIR",
	"RUNTIME_DIR",
	"PIP_TARGET",
	"PIP_CACHE_DIR",
	"NPM_CONFIG_PREFIX",
	"GOCLAW_PACKAGES_GITHUB_BIN_DIR",
	"GOCLAW_PACKAGES_GITHUB_MANIFEST",
}

// doctorPathListEnvKeys are non-secret path-list environment variables
// inspected for container-path assumptions (Check C).
var doctorPathListEnvKeys = []string{
	"PYTHONPATH",
	"NODE_PATH",
}

// allowedServiceEnvKeys is the strict allowlist of non-secret keys extracted
// from LaunchAgent plists and systemd unit/environment files.
var allowedServiceEnvKeys = func() map[string]struct{} {
	m := make(map[string]struct{}, len(doctorSinglePathEnvKeys)+len(doctorPathListEnvKeys)+1)
	m["PATH"] = struct{}{}
	for _, k := range doctorSinglePathEnvKeys {
		m[k] = struct{}{}
	}
	for _, k := range doctorPathListEnvKeys {
		m[k] = struct{}{}
	}
	return m
}()

func isAllowedServiceEnvKey(key string) bool {
	_, ok := allowedServiceEnvKeys[key]
	return ok
}

func defaultConvertBinaryPlist(path string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "plutil", "-convert", "xml1", "-o", "-", path).Output()
	if err != nil {
		return nil, fmt.Errorf("convert binary plist via plutil: %w", err)
	}
	return out, nil
}

// discoverManagedServices locates OS-managed GoClaw service definitions for
// the target OS in env without touching host directories outside env's configured roots.
func discoverManagedServices(env *doctorEnv) []managedServiceSpec {
	switch env.goos {
	case "darwin":
		return discoverLaunchdServices(env)
	case "linux":
		return discoverSystemdServices(env)
	default:
		return nil
	}
}

func discoverLaunchdServices(env *doctorEnv) []managedServiceSpec {
	dirs := env.effectiveLaunchdDirs()
	seen := make(map[string]struct{})
	var paths []string

	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		// Always probe canonical local.goclaw.plist directly if present.
		canonical := filepath.Join(dir, "local.goclaw.plist")
		if info, err := env.stat(canonical); err == nil && !info.IsDir() {
			clean := filepath.Clean(canonical)
			if _, ok := seen[clean]; !ok {
				seen[clean] = struct{}{}
				paths = append(paths, clean)
			}
		}

		entries, err := env.readDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			lower := strings.ToLower(entry.Name())
			if !strings.HasSuffix(lower, ".plist") || !strings.Contains(lower, "goclaw") {
				continue
			}
			clean := filepath.Clean(filepath.Join(dir, entry.Name()))
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			paths = append(paths, clean)
		}
	}

	sort.Strings(paths)
	if len(paths) == 0 {
		return nil
	}

	services := make([]managedServiceSpec, 0, len(paths))
	for _, p := range paths {
		svc := managedServiceSpec{
			Kind: serviceKindLaunchd,
			Name: filepath.Base(p),
			Path: p,
			Env:  make(map[string]string),
		}
		raw, err := env.readFile(p)
		if err != nil {
			svc.ParseErr = fmt.Errorf("read plist: %w", err)
			services = append(services, svc)
			continue
		}
		if bytes.HasPrefix(raw, []byte("bplist")) {
			if env.convertBinaryPlist == nil {
				svc.ParseErr = errors.New("binary plist cannot be converted in this environment")
				services = append(services, svc)
				continue
			}
			xmlData, convErr := env.convertBinaryPlist(p)
			if convErr != nil {
				svc.ParseErr = convErr
				services = append(services, svc)
				continue
			}
			raw = xmlData
		}
		parsed, parseErr := parseLaunchdPlist(raw)
		if parseErr != nil {
			svc.ParseErr = parseErr
			services = append(services, svc)
			continue
		}
		parsed.Kind = serviceKindLaunchd
		parsed.Name = filepath.Base(p)
		parsed.Path = p
		services = append(services, *parsed)
	}
	return services
}

// parseLaunchdPlist parses an XML Apple launchd property list into a managedServiceSpec.
// Only allowlisted non-secret keys are extracted from EnvironmentVariables.
func parseLaunchdPlist(data []byte) (*managedServiceSpec, error) {
	dec := xml.NewDecoder(bytes.NewReader(data))
	// Find root <plist> and its top-level <dict>.
	rootDict, err := findFirstStartElement(dec, "dict")
	if err != nil {
		return nil, fmt.Errorf("invalid plist XML: %w", err)
	}

	svc := &managedServiceSpec{
		Kind: serviceKindLaunchd,
		Env:  make(map[string]string),
	}

	if err := parsePlistRootDict(dec, rootDict, svc); err != nil {
		return nil, err
	}
	return svc, nil
}

func findFirstStartElement(dec *xml.Decoder, localName string) (xml.StartElement, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return xml.StartElement{}, fmt.Errorf("missing <%s> element", localName)
			}
			return xml.StartElement{}, err
		}
		if se, ok := tok.(xml.StartElement); ok && se.Name.Local == localName {
			return se, nil
		}
	}
}

func nextPlistStartOrEnd(dec *xml.Decoder, endName string) (xml.StartElement, bool, error) {
	for {
		tok, err := dec.Token()
		if err != nil {
			return xml.StartElement{}, false, err
		}
		switch t := tok.(type) {
		case xml.StartElement:
			return t, true, nil
		case xml.EndElement:
			if t.Name.Local == endName {
				return xml.StartElement{}, false, nil
			}
			return xml.StartElement{}, false, fmt.Errorf("unexpected closing tag </%s> while reading <%s>", t.Name.Local, endName)
		}
		// Ignore CharData, Comment, Directive, ProcInst.
	}
}

func readXMLElementText(dec *xml.Decoder, start xml.StartElement) (string, error) {
	var sb strings.Builder
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return "", err
		}
		switch t := tok.(type) {
		case xml.CharData:
			if depth == 1 {
				sb.Write(t)
			}
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
			if depth == 0 && t.Name.Local != start.Name.Local {
				return "", fmt.Errorf("mismatched closing tag </%s> for <%s>", t.Name.Local, start.Name.Local)
			}
		}
	}
	return sb.String(), nil
}

func skipXMLValue(dec *xml.Decoder, start xml.StartElement) error {
	depth := 1
	for depth > 0 {
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
		case xml.EndElement:
			depth--
		}
	}
	return nil
}

func parsePlistRootDict(dec *xml.Decoder, _ xml.StartElement, svc *managedServiceSpec) error {
	for {
		keyElem, ok, err := nextPlistStartOrEnd(dec, "dict")
		if err != nil {
			return fmt.Errorf("parse plist dict: %w", err)
		}
		if !ok {
			return nil
		}
		if keyElem.Name.Local != "key" {
			if err := skipXMLValue(dec, keyElem); err != nil {
				return fmt.Errorf("skip unexpected plist element <%s>: %w", keyElem.Name.Local, err)
			}
			continue
		}
		keyName, err := readXMLElementText(dec, keyElem)
		if err != nil {
			return fmt.Errorf("read plist key: %w", err)
		}
		keyName = strings.TrimSpace(keyName)

		valElem, ok, err := nextPlistStartOrEnd(dec, "dict")
		if err != nil {
			return fmt.Errorf("read plist value for %q: %w", keyName, err)
		}
		if !ok {
			return fmt.Errorf("plist key %q missing value", keyName)
		}

		switch keyName {
		case "Label":
			if valElem.Name.Local == "string" {
				v, err := readXMLElementText(dec, valElem)
				if err != nil {
					return err
				}
				svc.Label = strings.TrimSpace(v)
			} else if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		case "Program":
			if valElem.Name.Local == "string" {
				v, err := readXMLElementText(dec, valElem)
				if err != nil {
					return err
				}
				svc.Program = strings.TrimSpace(v)
			} else if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		case "WorkingDirectory":
			if valElem.Name.Local == "string" {
				v, err := readXMLElementText(dec, valElem)
				if err != nil {
					return err
				}
				svc.WorkingDirectory = strings.TrimSpace(v)
			} else if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		case "Disabled":
			switch valElem.Name.Local {
			case "true":
				svc.Disabled = true
			case "false":
				svc.Disabled = false
			}
			if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		case "ProgramArguments":
			if valElem.Name.Local == "array" {
				args, err := parsePlistStringArray(dec)
				if err != nil {
					return err
				}
				svc.ProgramArguments = args
			} else if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		case "EnvironmentVariables":
			if valElem.Name.Local == "dict" {
				if err := parsePlistEnvDict(dec, svc); err != nil {
					return err
				}
			} else if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		default:
			if err := skipXMLValue(dec, valElem); err != nil {
				return err
			}
		}
	}
}

func parsePlistStringArray(dec *xml.Decoder) ([]string, error) {
	var out []string
	for {
		elem, ok, err := nextPlistStartOrEnd(dec, "array")
		if err != nil {
			return nil, fmt.Errorf("parse plist array: %w", err)
		}
		if !ok {
			return out, nil
		}
		if elem.Name.Local == "string" {
			v, err := readXMLElementText(dec, elem)
			if err != nil {
				return nil, err
			}
			out = append(out, v)
		} else if err := skipXMLValue(dec, elem); err != nil {
			return nil, err
		}
	}
}

func parsePlistEnvDict(dec *xml.Decoder, svc *managedServiceSpec) error {
	for {
		keyElem, ok, err := nextPlistStartOrEnd(dec, "dict")
		if err != nil {
			return fmt.Errorf("parse plist EnvironmentVariables: %w", err)
		}
		if !ok {
			return nil
		}
		if keyElem.Name.Local != "key" {
			if err := skipXMLValue(dec, keyElem); err != nil {
				return err
			}
			continue
		}
		envKey, err := readXMLElementText(dec, keyElem)
		if err != nil {
			return err
		}
		envKey = strings.TrimSpace(envKey)

		valElem, ok, err := nextPlistStartOrEnd(dec, "dict")
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("EnvironmentVariables key %q missing value", envKey)
		}
		if valElem.Name.Local == "string" {
			envVal, err := readXMLElementText(dec, valElem)
			if err != nil {
				return err
			}
			recordAllowedServiceEnv(svc, envKey, envVal)
		} else if err := skipXMLValue(dec, valElem); err != nil {
			return err
		}
	}
}

func recordAllowedServiceEnv(svc *managedServiceSpec, key, val string) {
	key = strings.TrimSpace(key)
	if !isAllowedServiceEnvKey(key) {
		return
	}
	if svc.Env == nil {
		svc.Env = make(map[string]string)
	}
	svc.Env[key] = val
	if key == "PATH" && strings.TrimSpace(val) != "" {
		svc.HasExplicitPATH = true
	}
}

// isGoClawGatewaySystemdUnit matches gateway service units while skipping
// auxiliary timers/backup units such as goclaw-backup-r2.service.
func isGoClawGatewaySystemdUnit(filename string) bool {
	lower := strings.ToLower(filename)
	if lower == "goclaw.service" {
		return true
	}
	return strings.HasPrefix(lower, "goclaw-gateway") && strings.HasSuffix(lower, ".service")
}

func discoverSystemdServices(env *doctorEnv) []managedServiceSpec {
	dirs := env.effectiveSystemdDirs()
	seen := make(map[string]struct{})
	var paths []string

	for _, dir := range dirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		entries, err := env.readDir(dir)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if entry.IsDir() {
				continue
			}
			if !isGoClawGatewaySystemdUnit(entry.Name()) {
				continue
			}
			clean := filepath.Clean(filepath.Join(dir, entry.Name()))
			if _, ok := seen[clean]; ok {
				continue
			}
			seen[clean] = struct{}{}
			paths = append(paths, clean)
		}
	}

	sort.Strings(paths)
	if len(paths) == 0 {
		return nil
	}

	services := make([]managedServiceSpec, 0, len(paths))
	for _, p := range paths {
		svc := managedServiceSpec{
			Kind:  serviceKindSystemd,
			Name:  filepath.Base(p),
			Path:  p,
			Label: filepath.Base(p),
			Env:   make(map[string]string),
		}
		raw, err := env.readFile(p)
		if err != nil {
			svc.ParseErr = fmt.Errorf("read systemd unit: %w", err)
			services = append(services, svc)
			continue
		}
		parseSystemdUnit(raw, &svc, env.readFile)
		services = append(services, svc)
	}
	return services
}

// parseSystemdUnit parses [Service] directives from a systemd unit file.
// It supports trailing backslash line continuations, ExecStart prefix flags,
// multi-entry Environment= lines, and EnvironmentFile= with strict env allowlisting.
func parseSystemdUnit(data []byte, svc *managedServiceSpec, readFile func(string) ([]byte, error)) {
	lines := joinSystemdContinuationLines(string(data))
	inService := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";") {
			continue
		}
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			section := strings.TrimSpace(trimmed[1 : len(trimmed)-1])
			inService = strings.EqualFold(section, "Service")
			continue
		}
		if !inService {
			continue
		}

		eq := strings.IndexByte(trimmed, '=')
		if eq <= 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:eq])
		val := strings.TrimSpace(trimmed[eq+1:])

		switch key {
		case "ExecStart":
			if val == "" {
				// Empty ExecStart= resets previous ExecStart directives in systemd.
				svc.Program = ""
				svc.ProgramArguments = nil
				continue
			}
			tokens := tokenizeSystemdLine(val)
			if len(tokens) == 0 {
				continue
			}
			tokens[0] = stripSystemdExecPrefixes(tokens[0])
			svc.Program = tokens[0]
			svc.ProgramArguments = tokens
		case "WorkingDirectory":
			svc.WorkingDirectory = unquoteSimple(val)
		case "Environment":
			for _, token := range tokenizeSystemdLine(val) {
				if k, v, ok := strings.Cut(token, "="); ok {
					recordAllowedServiceEnv(svc, k, v)
				}
			}
		case "EnvironmentFile":
			if readFile == nil {
				continue
			}
			optional := strings.HasPrefix(val, "-")
			envPath := strings.TrimSpace(strings.TrimPrefix(val, "-"))
			envPath = unquoteSimple(envPath)
			if envPath == "" {
				continue
			}
			rawEnv, err := readFile(envPath)
			if err != nil {
				if errors.Is(err, os.ErrPermission) {
					svc.EnvFileNotices = append(svc.EnvFileNotices,
						fmt.Sprintf("EnvironmentFile %q is unreadable (permission denied); service env checks may be incomplete", envPath))
				} else if !optional && !errors.Is(err, os.ErrNotExist) {
					svc.EnvFileNotices = append(svc.EnvFileNotices,
						fmt.Sprintf("EnvironmentFile %q could not be read (%v)", envPath, err))
				}
				continue
			}
			parseEnvFileAllowlisted(rawEnv, svc)
		}
	}
}

func joinSystemdContinuationLines(content string) []string {
	var out []string
	var current strings.Builder
	continuing := false

	scanner := bufio.NewScanner(strings.NewReader(content))
	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		trimmed := strings.TrimSpace(line)
		if !continuing && (strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, ";")) {
			continue
		}
		if part, ok := strings.CutSuffix(line, `\`); ok {
			if continuing {
				current.WriteByte(' ')
				current.WriteString(strings.TrimLeft(part, " \t"))
			} else {
				current.WriteString(part)
			}
			continuing = true
			continue
		}
		if continuing {
			current.WriteByte(' ')
			current.WriteString(strings.TrimLeft(line, " \t"))
			out = append(out, current.String())
			current.Reset()
			continuing = false
		} else {
			out = append(out, line)
		}
	}
	if continuing && current.Len() > 0 {
		out = append(out, current.String())
	}
	return out
}

// tokenizeSystemdLine splits a systemd directive RHS into quote-aware tokens
// without corrupting unescaped Windows path backslashes in cross-platform tests.
func tokenizeSystemdLine(s string) []string {
	var tokens []string
	var buf strings.Builder
	inToken := false
	var quote byte

	for i := 0; i < len(s); i++ {
		ch := s[i]
		if quote != 0 {
			if ch == '\\' && quote == '"' && i+1 < len(s) {
				next := s[i+1]
				if next == '"' || next == '\\' {
					buf.WriteByte(next)
					i++
					continue
				}
			}
			if ch == quote {
				quote = 0
				continue
			}
			buf.WriteByte(ch)
			continue
		}

		switch ch {
		case ' ', '\t':
			if inToken {
				tokens = append(tokens, buf.String())
				buf.Reset()
				inToken = false
			}
		case '"', '\'':
			quote = ch
			inToken = true
		case '\\':
			inToken = true
			if i+1 < len(s) {
				next := s[i+1]
				if next == ' ' || next == '\t' || next == '"' || next == '\'' || next == '\\' {
					buf.WriteByte(next)
					i++
					continue
				}
			}
			buf.WriteByte(ch)
		default:
			inToken = true
			buf.WriteByte(ch)
		}
	}
	if inToken {
		tokens = append(tokens, buf.String())
	}
	return tokens
}

// stripSystemdExecPrefixes removes leading systemd ExecStart= modifiers
// (-, @, +, !, :) in any combination (e.g. "-@", "!!").
func stripSystemdExecPrefixes(cmd string) string {
	for len(cmd) > 0 {
		switch cmd[0] {
		case '-', '@', '+', '!', ':':
			cmd = cmd[1:]
		default:
			return cmd
		}
	}
	return cmd
}

func parseEnvFileAllowlisted(data []byte, svc *managedServiceSpec) {
	scanner := bufio.NewScanner(bytes.NewReader(data))
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if after, ok := strings.CutPrefix(line, "export "); ok {
			line = strings.TrimSpace(after)
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		recordAllowedServiceEnv(svc, k, unquoteSimple(strings.TrimSpace(v)))
	}
}

func unquoteSimple(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}
