package platform

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

type Paths struct {
	DataDir      string
	LogDir       string
	LogFile      string
	DatabaseFile string
}

func NewPaths(dataDir string) Paths {
	return Paths{
		DataDir:      dataDir,
		LogDir:       filepath.Join(dataDir, "logs"),
		LogFile:      filepath.Join(dataDir, "logs", "nexterm.log"),
		DatabaseFile: filepath.Join(dataDir, "data.db"),
	}
}

func DesktopPaths(override string) (Paths, error) {
	if override != "" {
		return NewPaths(override), nil
	}
	home, err := os.UserHomeDir()
	if err != nil && runtime.GOOS != "android" {
		return Paths{}, err
	}
	if runtime.GOOS == "android" {
		if filesDir, ok := androidFilesDir(); ok {
			home = filesDir
		}
	}
	dataDir, err := desktopDataDir(runtime.GOOS, home)
	if err != nil {
		return Paths{}, err
	}
	return NewPaths(dataDir), nil
}

// Android app processes have no HOME (see KeepUserHome); the package name is the process name, so the private directory path can be derived deterministically.
func androidFilesDir() (string, bool) {
	raw, err := os.ReadFile("/proc/self/cmdline")
	if err != nil {
		return "", false
	}
	name := string(raw)
	if i := strings.IndexByte(name, 0); i >= 0 {
		name = name[:i]
	}
	if i := strings.IndexByte(name, ':'); i >= 0 {
		name = name[:i]
	}
	name = strings.TrimSpace(name)
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return androidPrivateFilesDir(os.Getuid(), name), true
}

// androidUIDsPerUser is AID_USER_OFFSET: the uid range Android gives each user. A work profile, Secure Folder or
// secondary user has a non-zero user id and its own data and shared storage directories.
const androidUIDsPerUser = 100000

func androidPrivateFilesDir(uid int, packageName string) string {
	// /data/data is /data/user/0; user 0 keeps the path existing installs resolved to.
	if user := uid / androidUIDsPerUser; user > 0 {
		return "/data/user/" + strconv.Itoa(user) + "/" + packageName + "/files"
	}
	return "/data/data/" + packageName + "/files"
}

// androidUserAndPackage reads back the user id and package name androidPrivateFilesDir put into filesDir.
func androidUserAndPackage(filesDir string) (user, packageName string) {
	packageDir := filepath.Dir(filesDir)
	user = "0"
	if parent := filepath.Dir(packageDir); filepath.Base(filepath.Dir(parent)) == "user" {
		user = filepath.Base(parent)
	}
	return user, filepath.Base(packageDir)
}

func ServerPaths(override string) (Paths, error) {
	workingDir, err := os.Getwd()
	if err != nil {
		return Paths{}, err
	}
	dataDir, err := serverDataDir(override, workingDir, os.Getenv)
	if err != nil {
		return Paths{}, err
	}
	return NewPaths(dataDir), nil
}

func (p Paths) Prepare() error {
	if p.DataDir == "" {
		return fmt.Errorf("data directory is empty")
	}
	if err := os.MkdirAll(p.DataDir, 0o700); err != nil {
		return err
	}
	return os.MkdirAll(p.LogDir, 0o700)
}

func desktopDataDir(goos, home string) (string, error) {
	switch goos {
	case "android":
		if home == "" {
			return "", fmt.Errorf("home directory is empty")
		}
		return filepath.Join(home, "nexterm"), nil
	case "darwin", "linux", "windows", "ios":
		if home == "" {
			return "", fmt.Errorf("home directory is empty")
		}
		if goos == "ios" {
			return filepath.Join(home, "Library", "Application Support", "nexterm"), nil
		}
		return filepath.Join(home, ".config", "nexterm"), nil
	default:
		return "", fmt.Errorf("unsupported desktop OS %s", goos)
	}
}

func serverDataDir(override, workingDir string, getenv func(string) string) (string, error) {
	if override != "" {
		return override, nil
	}
	if value := getenv("NEXTERM_DATA_DIR"); value != "" {
		return value, nil
	}
	if workingDir == "" {
		return "", fmt.Errorf("working directory is empty")
	}
	return filepath.Join(workingDir, "data"), nil
}
