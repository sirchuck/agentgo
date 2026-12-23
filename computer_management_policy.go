package main

// Computer Management Mode authorizes exact host actions. This policy layer is
// deliberately separate from the ProjectWork runner. It is an application
// permission boundary, not an operating-system sandbox or an elevation bypass.
import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
)

type computerManagementCommand struct {
	Label            string             `json:"label"`
	Action           string             `json:"action"`
	Executable       string             `json:"executable"`
	ExecutableSHA256 string             `json:"executableSHA256,omitempty"`
	Args             []string           `json:"args"`
	WorkingDirectory string             `json:"workingDirectory"`
	ReadPaths        []string           `json:"readPaths"`
	WritePaths       []string           `json:"writePaths"`
	Network          []cmmNetworkIntent `json:"network,omitempty"`
}

func computerManagementPathEqual(a, b string) bool {
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

func computerManagementPathContains(root, candidate string) bool {
	if runtime.GOOS == "windows" {
		root, candidate = strings.ToLower(root), strings.ToLower(candidate)
	}
	rel, err := filepath.Rel(root, candidate)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func computerManagementLocalPath(value string) (string, error) {
	if value == "" || value != strings.TrimSpace(value) || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n*?") {
		return "", errors.New("use an exact absolute local path without wildcards")
	}
	// UNC, device namespaces and URL paths must never become another host target.
	slashed := strings.ReplaceAll(value, "\\", "/")
	if strings.HasPrefix(slashed, "//") || strings.Contains(value, "://") || !filepath.IsAbs(value) {
		return "", errors.New("Computer Management Mode accepts absolute paths on this computer only")
	}
	clean := filepath.Clean(value)
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return "", errors.New("the selected local file or folder does not exist or cannot be inspected")
	}
	resolved, err = filepath.Abs(resolved)
	if err != nil {
		return "", err
	}
	if strings.HasPrefix(strings.ReplaceAll(resolved, "\\", "/"), "//") {
		return "", errors.New("network folders are not Computer Management targets")
	}
	if err := computerManagementLocalVolume(resolved); err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func computerManagementProtectionPath(value string) string {
	if value == "" {
		return ""
	}
	clean, err := filepath.Abs(value)
	if err != nil {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		clean = resolved
	} else if errors.Is(err, os.ErrNotExist) {
		// A write argument can name a new file. Resolve its existing parents so
		// a symlink to AgentGO cannot hide behind a not-yet-created leaf name.
		parent, missing := clean, []string{}
		for {
			next := filepath.Dir(parent)
			if next == parent {
				break
			}
			missing = append(missing, filepath.Base(parent))
			parent = next
			if resolved, err := filepath.EvalSymlinks(parent); err == nil {
				clean = resolved
				for i := len(missing) - 1; i >= 0; i-- {
					clean = filepath.Join(clean, missing[i])
				}
				break
			}
		}
	}
	return filepath.Clean(clean)
}

func (a *App) computerManagementCheckProtectedPath(path string, includesChildren bool) error {
	// The full internal data tree is protected, including approvals, session
	// state, credentials, backups and logs. ProjectWork keeps its own runner.
	for _, root := range []string{a.appRoot, a.cfg.WorkRoot} {
		protected := computerManagementProtectionPath(root)
		if protected != "" && (computerManagementPathContains(protected, path) || includesChildren && computerManagementPathContains(path, protected)) {
			return errors.New("AgentGO's installation and internal data are protected from Computer Management commands")
		}
	}
	for _, file := range []string{a.configPath, a.modelsPath, a.cfg.TLSKeyFile, a.cfg.TLSCertFile} {
		protected := computerManagementProtectionPath(file)
		if protected != "" && (computerManagementPathEqual(protected, path) || includesChildren && computerManagementPathContains(path, protected)) {
			return errors.New("AgentGO configuration and credential files are protected")
		}
	}
	return nil
}

func computerManagementExecutableDigest(path string) (string, error) {
	f, err := os.OpenFile(path, cmmFileOpenFlags(os.O_RDONLY), 0)
	if err != nil {
		return "", errors.New("the executable cannot be inspected")
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > 256<<20 {
		return "", errors.New("select a regular executable file no larger than 256 MiB")
	}
	if cmmDirectFilesSupported() {
		if err := cmmCheckExecutableHandle(f, info); err != nil {
			return "", err
		}
		opened, err := cmmFileHandlePath(f)
		if err != nil || !computerManagementPathEqual(opened, path) {
			return "", errors.New("the executable path changed during inspection")
		}
	}
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, (256<<20)+1))
	if err != nil || n > 256<<20 {
		return "", errors.New("the executable could not be identified")
	}
	after, err := f.Stat()
	if err != nil || info.Size() != after.Size() || !info.ModTime().Equal(after.ModTime()) {
		return "", errors.New("the executable changed during inspection; review it again")
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func computerManagementExecutableName(path string) string {
	name := strings.ToLower(filepath.Base(path))
	for _, suffix := range []string{".exe", ".com", ".cmd", ".bat", ".ps1", ".sh"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return name
}

func computerManagementRemoteCommand(command computerManagementCommand) bool {
	// No remote-administration executor is implemented or accepted. Opaque
	// interpreters receive one-time review; this list is an additional screen,
	// not a claim that executable behavior can be inferred from its filename.
	switch computerManagementExecutableName(command.Executable) {
	case "ssh", "plink", "psexec", "psexec64", "winrs", "winrm", "mstsc", "wmic", "enter-pssession", "new-pssession", "scp", "sftp":
		return true
	}
	for _, arg := range command.Args {
		value := strings.ToLower(strings.TrimSpace(arg))
		if strings.HasPrefix(value, "\\\\") || strings.HasPrefix(value, "//") || value == "-computername" || value == "-cn" || value == "--remote" || value == "-session" || strings.HasPrefix(value, "-computername:") || strings.HasPrefix(value, "/node:") {
			return true
		}
		for _, verb := range []string{"invoke-command", "enter-pssession", "new-pssession", "ssh ", "psexec ", "winrs "} {
			if strings.Contains(value, verb) {
				return true
			}
		}
	}
	return false
}

func computerManagementSensitiveReason(command computerManagementCommand) string {
	exe := computerManagementExecutableName(command.Executable)
	if reason := cmmNetworkSensitiveReason(command.Network); reason != "" {
		return reason
	}
	if command.Action == "force-stop" {
		return "Forcing an application to stop may lose unsaved work and needs fresh Allow Once approval."
	}
	if strings.HasPrefix(exe, "setup") || strings.HasPrefix(exe, "unins") || strings.HasSuffix(exe, "installer") {
		return "An installer or uninstaller needs fresh approval for each operation."
	}
	switch exe {
	case "cmd", "powershell", "pwsh", "bash", "sh", "zsh", "fish", "cscript", "wscript", "python", "python3", "node", "ruby", "perl", "rundll32", "regsvr32", "mshta":
		return "A command interpreter or script needs fresh approval for each operation."
	case "rm", "rmdir", "del", "erase", "rd", "format", "diskpart", "mkfs", "dd", "shred", "wipe", "bcdedit", "reg", "netsh", "net", "sc", "icacls", "cacls", "chmod", "chown", "chgrp", "takeown", "iptables", "nft", "ufw", "firewall-cmd", "route", "shutdown", "reboot", "poweroff":
		return "A destructive, system, security or permissions change needs fresh approval."
	case "winget", "choco", "scoop", "msiexec", "apt", "apt-get", "dnf", "yum", "zypper", "pacman", "dpkg", "rpm", "snap", "flatpak", "brew", "installer", "pip", "pip3", "sudo", "doas", "pkexec", "runas":
		return "Installation, removal or administrator elevation needs fresh approval. Windows UAC still applies."
	}
	for _, suffix := range []string{".ps1", ".bat", ".cmd", ".sh", ".msi", ".vbs", ".js", ".py"} {
		if strings.HasSuffix(strings.ToLower(command.Executable), suffix) {
			return "A script or installer needs fresh approval for each operation."
		}
	}
	for _, arg := range command.Args {
		lower := strings.ToLower(strings.TrimSpace(arg))
		for _, flag := range []string{"--host", "--bind", "--listen", "--public", "--public-ip", "--address"} {
			if lower == flag || strings.HasPrefix(lower, flag+"=") {
				return "A network binding or visibility change needs fresh approval."
			}
		}
		switch lower {
		case "install", "uninstall", "remove", "delete", "erase", "format", "upgrade", "reinstall", "--force", "-force", "/f", "-9", "--privileged":
			return "This operation may install, remove, force-stop or change system resources and needs fresh approval."
		}
		if strings.ContainsAny(arg, "\r\n;|`") || strings.Contains(arg, "$(") || strings.Contains(arg, "&&") || strings.Contains(arg, "||") {
			return "Opaque command syntax needs fresh approval for each operation."
		}
	}
	if reason := agenticSystemApprovalReason(workModeAgenticCommand{Type: workModeAgenticCommandDirect, Executable: command.Executable, Args: command.Args}); reason != "" {
		return reason
	}
	if len(command.WritePaths) > 0 {
		return "Requested host file changes need fresh approval; folder permissions remain separate."
	}
	return ""
}

// Resolve explicit path options before scope/protected-path checks. Unknown
// option syntax containing an attached absolute path is refused rather than
// silently treating it as an ordinary flag.
func cmmCommandPathArgument(arg string) (string, error) {
	value := strings.Trim(arg, "\"'")
	if strings.Contains(value, "://") {
		return "", nil
	}
	if _, part, ok := strings.Cut(value, "="); ok {
		return strings.Trim(part, "\"'"), nil
	}
	if strings.HasPrefix(value, "/") {
		if name, part, ok := strings.Cut(value, ":"); ok && !strings.ContainsAny(strings.TrimPrefix(name, "/"), "/\\") && genericAbsolutePath(part) {
			return strings.Trim(part, "\"'"), nil
		}
	}
	if strings.HasPrefix(value, "-") {
		for _, prefix := range []string{"-o", "-I", "-L"} {
			if strings.HasPrefix(value, prefix) && len(value) > len(prefix) {
				part := strings.Trim(value[len(prefix):], "\"'")
				if genericAbsolutePath(part) {
					return part, nil
				}
			}
		}
		if strings.Contains(value, "/") || strings.Contains(value, "\\") || strings.Contains(value, ":") {
			return "", errors.New("use a separate argument or name=path for explicit path options")
		}
		return "", nil
	}
	return value, nil
}

func (a *App) normalizeComputerManagementCommand(command computerManagementCommand) (computerManagementCommand, error) {
	command.Label = strings.TrimSpace(command.Label)
	if len(command.Label) == 0 || len(command.Label) > 160 || strings.ContainsAny(command.Label, "\x00\r\n") {
		return command, errors.New("give this exact command a label of 1–160 characters")
	}
	switch command.Action {
	case "start", "stop", "force-stop", "restart", "status", "run":
	default:
		return command, errors.New("choose start, stop, force-stop, restart, status or run")
	}
	var err error
	if command.Executable, err = computerManagementLocalPath(command.Executable); err != nil {
		return command, fmt.Errorf("executable: %w", err)
	}
	if err = a.computerManagementCheckProtectedPath(command.Executable, false); err != nil {
		return command, err
	}
	if command.WorkingDirectory, err = computerManagementLocalPath(command.WorkingDirectory); err != nil {
		return command, fmt.Errorf("working directory: %w", err)
	}
	info, err := os.Stat(command.WorkingDirectory)
	if err != nil || !info.IsDir() {
		return command, errors.New("working directory must be an existing local folder")
	}
	if err = a.computerManagementCheckProtectedPath(command.WorkingDirectory, true); err != nil {
		return command, err
	}
	if command.Args == nil {
		command.Args = []string{}
	}
	if len(command.Args) > 64 {
		return command, errors.New("a command may contain at most 64 exact arguments")
	}
	argumentBytes := 0
	for _, arg := range command.Args {
		argumentBytes += len(arg)
		if strings.ContainsRune(arg, 0) || len(arg) > 4096 || argumentBytes > 16384 {
			return command, errors.New("arguments are too long or contain an invalid null character")
		}
		// Check explicit path arguments as well as the declared access scope.
		// This catches a direct tool targeting AgentGO configuration. It is not
		// a substitute for validating actual operation targets in an executor.
		candidate, pathErr := cmmCommandPathArgument(arg)
		if pathErr != nil {
			return command, pathErr
		}
		if candidate != "" && !strings.Contains(candidate, "://") {
			if !filepath.IsAbs(candidate) {
				candidate = filepath.Join(command.WorkingDirectory, candidate)
			}
			candidate = computerManagementProtectionPath(candidate)
			if candidate != "" {
				if err := a.computerManagementCheckProtectedPath(candidate, false); err != nil {
					return command, err
				}
			}
		}
	}
	for _, paths := range []*[]string{&command.ReadPaths, &command.WritePaths} {
		if len(*paths) > 16 {
			return command, errors.New("at most 16 paths are allowed in each access scope")
		}
		out := []string{}
		seen := map[string]bool{}
		for _, path := range *paths {
			canonical, pathErr := computerManagementLocalPath(path)
			if pathErr != nil {
				return command, pathErr
			}
			if err := a.computerManagementCheckProtectedPath(canonical, true); err != nil {
				return command, err
			}
			key := canonical
			if runtime.GOOS == "windows" {
				key = strings.ToLower(key)
			}
			if !seen[key] {
				out = append(out, canonical)
				seen[key] = true
			}
		}
		sort.Strings(out)
		*paths = out
	}
	if computerManagementRemoteCommand(command) {
		return command, errors.New("Computer Management Mode cannot administer other computers")
	}
	command, err = cmmNormalizeNetworkCommand(command)
	if err != nil {
		return command, err
	}
	// Never trust a caller-supplied fingerprint, and recheck this identity at
	// approval and final authorization so replacing an executable needs consent.
	command.ExecutableSHA256, err = computerManagementExecutableDigest(command.Executable)
	return command, err
}

func computerManagementCommandKey(command computerManagementCommand) string {
	command.Label = "" // The display label is not an authority or identity.
	if runtime.GOOS == "windows" {
		command.Executable = strings.ToLower(command.Executable)
		command.WorkingDirectory = strings.ToLower(command.WorkingDirectory)
		command.ReadPaths = append([]string{}, command.ReadPaths...)
		command.WritePaths = append([]string{}, command.WritePaths...)
		for i := range command.ReadPaths {
			command.ReadPaths[i] = strings.ToLower(command.ReadPaths[i])
		}
		for i := range command.WritePaths {
			command.WritePaths[i] = strings.ToLower(command.WritePaths[i])
		}
		sort.Strings(command.ReadPaths)
		sort.Strings(command.WritePaths)
	}
	b, _ := json.Marshal(command)
	digest := sha256.Sum256(b)
	return hex.EncodeToString(digest[:])
}
