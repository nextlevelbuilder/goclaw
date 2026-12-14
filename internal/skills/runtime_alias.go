package skills

// Windows installations commonly expose the Python 3 interpreter and pip as
// python.exe/pip.exe instead of the Unix-style python3/pip3. RuntimeStatus and
// the dependency checker keep those canonical names, so every lookup resolves
// them through the alias table below. Keeping the table in one place stops the
// readiness check and the dependency probes from drifting apart, and passing
// goos explicitly keeps the contract testable on any host, including Linux CI
// where the Windows branch never runs.

// runtimeBinaryCandidates returns the executable names to try for a canonical
// runtime name, most preferred first. goos is a parameter rather than
// runtime.GOOS so tests can exercise every platform from any host.
func runtimeBinaryCandidates(name, goos string) []string {
	candidates := []string{name}
	if goos == "windows" {
		switch name {
		case "python3":
			candidates = append(candidates, "python")
		case "pip3":
			candidates = append(candidates, "pip")
		}
	}
	return candidates
}

// resolveRuntimeBinary resolves name to an executable path, accepting the
// platform aliases reported by runtimeBinaryCandidates. lookPath is exec.LookPath
// in production and is injectable so the alias resolution can be tested without
// touching PATH or depending on the host OS.
func resolveRuntimeBinary(name, goos string, lookPath func(string) (string, error)) (string, error) {
	var lastErr error
	for _, candidate := range runtimeBinaryCandidates(name, goos) {
		path, err := lookPath(candidate)
		if err == nil {
			return path, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// probeCommand returns the executable a dependency probe must run: the resolved
// path when the runtime is installed, otherwise name itself. The fallback keeps
// the historical behaviour where the probe still runs and reports the real
// execution error instead of being skipped silently.
func probeCommand(name, goos string, lookPath func(string) (string, error)) string {
	if path, err := resolveRuntimeBinary(name, goos, lookPath); err == nil {
		return path
	}
	return name
}
