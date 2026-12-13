package antigravity

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func mockServiceRunner(t *testing.T, fn func(name string, args ...string) ([]byte, error)) {
	t.Helper()
	orig := runServiceCmd
	runServiceCmd = fn
	t.Cleanup(func() {
		runServiceCmd = orig
	})
}

func mockServiceStarter(t *testing.T, fn func(name string, args ...string) error) {
	t.Helper()
	orig := startServiceCmd
	startServiceCmd = fn
	t.Cleanup(func() {
		startServiceCmd = orig
	})
}

func setServiceTestHome(t *testing.T, home string) {
	t.Helper()
	// os.UserHomeDir uses HOME on Unix, but USERPROFILE on Windows.
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
}

func TestInstallSystemdUserSuccess(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)

	var calls [][]string
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	})

	binPath := `/opt/My "Apps"/kira-antigravity`
	msg, err := installSystemdUser(binPath)
	if err != nil {
		t.Fatalf("installSystemdUser: %v", err)
	}
	unitPath := filepath.Join(home, ".config", "systemd", "user", "kira-antigravity.service")
	if !strings.Contains(msg, unitPath) {
		t.Fatalf("expected success message to mention %s, got %q", unitPath, msg)
	}
	raw, err := os.ReadFile(unitPath)
	if err != nil {
		t.Fatalf("read written unit: %v", err)
	}
	if !strings.Contains(string(raw), `ExecStart="/opt/My \"Apps\"/kira-antigravity" serve`) {
		t.Fatalf("unexpected unit content:\n%s", raw)
	}

	wantCalls := [][]string{
		{"systemctl", "--user", "daemon-reload"},
		{"systemctl", "--user", "enable", "kira-antigravity.service"},
		{"systemctl", "--user", "restart", "kira-antigravity.service"},
	}
	if !reflect.DeepEqual(calls, wantCalls) {
		t.Fatalf("systemctl calls = %#v, want %#v", calls, wantCalls)
	}
}

func TestInstallSystemdUserFailuresSurfaceActionableErrors(t *testing.T) {
	cases := []struct {
		name      string
		failStep  string
		output    string
		wantCalls int
		wantCmd   string
	}{
		{
			name:      "daemon-reload fails without user bus",
			failStep:  "daemon-reload",
			output:    "Failed to connect to bus: No medium found\n",
			wantCalls: 1,
			wantCmd:   "systemctl --user daemon-reload",
		},
		{
			name:      "enable fails",
			failStep:  "enable",
			output:    "Failed to enable unit: permission denied\n",
			wantCalls: 2,
			wantCmd:   "systemctl --user enable kira-antigravity.service",
		},
		{
			name:      "restart fails",
			failStep:  "restart",
			output:    "Job for kira-antigravity.service failed because the control process exited with error code.\n",
			wantCalls: 3,
			wantCmd:   "systemctl --user restart kira-antigravity.service",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			setServiceTestHome(t, home)

			sentinel := errors.New("exit status 1")
			callCount := 0
			mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
				callCount++
				if name == "systemctl" && len(args) >= 2 && args[1] == tc.failStep {
					return []byte(tc.output), sentinel
				}
				return nil, nil
			})

			msg, err := installSystemdUser("/usr/local/bin/kira-antigravity")
			if err == nil {
				t.Fatalf("expected error when %s fails, got msg=%q", tc.failStep, msg)
			}
			if !errors.Is(err, sentinel) {
				t.Fatalf("expected wrapped sentinel error, got %v", err)
			}
			if callCount != tc.wantCalls {
				t.Fatalf("callCount = %d, want %d", callCount, tc.wantCalls)
			}
			unitPath := filepath.Join(home, ".config", "systemd", "user", "kira-antigravity.service")
			if _, statErr := os.Stat(unitPath); statErr != nil {
				t.Fatalf("unit file should still be written before failure: %v", statErr)
			}
			errText := err.Error()
			for _, want := range []string{unitPath, tc.wantCmd, strings.TrimSpace(tc.output), "kira-antigravity serve"} {
				if !strings.Contains(errText, want) {
					t.Fatalf("error %q missing expected detail %q", errText, want)
				}
			}
		})
	}
}

func TestInstallLaunchAgentSuccess(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)

	var calls [][]string
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		// Best-effort teardown commands commonly fail on first install.
		if name == "launchctl" && len(args) > 0 && (args[0] == "bootout" || args[0] == "unload") {
			return []byte("Could not find specified service"), errors.New("exit status 113")
		}
		return nil, nil
	})

	msg, err := installLaunchAgent("/usr/local/bin/kira-antigravity")
	if err != nil {
		t.Fatalf("installLaunchAgent: %v", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "vn.kiraai.antigravity.plist")
	if !strings.Contains(msg, plistPath) {
		t.Fatalf("expected message to mention %s, got %q", plistPath, msg)
	}
	if _, err := os.Stat(plistPath); err != nil {
		t.Fatalf("expected plist written at %s: %v", plistPath, err)
	}
	// bootstrap succeeded, so legacy load must not be called.
	if len(calls) != 3 || calls[2][1] != "bootstrap" {
		t.Fatalf("expected 3 calls ending in bootstrap, got %#v", calls)
	}
}

func TestInstallLaunchAgentFallbackToLoad(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)

	var calls [][]string
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		if name == "launchctl" && len(args) > 0 && args[0] == "bootstrap" {
			return []byte("Bootstrap failed: 5: Input/output error"), errors.New("exit status 5")
		}
		return nil, nil
	})

	msg, err := installLaunchAgent("/usr/local/bin/kira-antigravity")
	if err != nil {
		t.Fatalf("expected fallback load to succeed, got %v", err)
	}
	if !strings.Contains(msg, "vn.kiraai.antigravity.plist") {
		t.Fatalf("unexpected msg: %q", msg)
	}
	if len(calls) != 4 || calls[3][1] != "load" {
		t.Fatalf("expected 4 calls ending in load fallback, got %#v", calls)
	}
}

func TestInstallLaunchAgentFailureSurfacesActionableError(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)

	bootErr := errors.New("exit status 5")
	loadErr := errors.New("exit status 1")
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		if name == "launchctl" && len(args) > 0 {
			switch args[0] {
			case "bootstrap":
				return []byte("Bootstrap failed: 5: Input/output error\n"), bootErr
			case "load":
				return []byte("Load failed: 125: Domain does not support specified action\n"), loadErr
			}
		}
		return nil, nil
	})

	msg, err := installLaunchAgent("/usr/local/bin/kira-antigravity")
	if err == nil {
		t.Fatalf("expected error when both bootstrap and load fail, got msg=%q", msg)
	}
	if !errors.Is(err, loadErr) {
		t.Fatalf("expected wrapped load fallback error, got %v", err)
	}
	plistPath := filepath.Join(home, "Library", "LaunchAgents", "vn.kiraai.antigravity.plist")
	if _, statErr := os.Stat(plistPath); statErr != nil {
		t.Fatalf("plist should still be written before failure: %v", statErr)
	}
	errText := err.Error()
	for _, want := range []string{
		plistPath,
		"Bootstrap failed: 5: Input/output error",
		"Load failed: 125: Domain does not support specified action",
		"launchctl bootstrap",
		"kira-antigravity serve",
	} {
		if !strings.Contains(errText, want) {
			t.Fatalf("error %q missing expected detail %q", errText, want)
		}
	}
}

func TestRestartServiceNoopWhenNotInstalled(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData"))

	called := false
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		called = true
		return nil, nil
	})
	mockServiceStarter(t, func(name string, args ...string) error {
		called = true
		return nil
	})

	for _, goos := range []string{"linux", "darwin", "windows", "freebsd"} {
		restarted, err := restartServiceForOS(goos)
		if err != nil {
			t.Fatalf("restartServiceForOS(%s) unexpected error: %v", goos, err)
		}
		if restarted {
			t.Fatalf("restartServiceForOS(%s) = true when not installed", goos)
		}
	}
	if called {
		t.Fatal("service runner must not be called when no service is installed")
	}
}

func TestRestartServiceLinuxSystemd(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)
	unitPath := filepath.Join(home, ".config", "systemd", "user", "kira-antigravity.service")
	if err := os.MkdirAll(filepath.Dir(unitPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(unitPath, []byte("[Unit]\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var calls [][]string
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		calls = append(calls, append([]string{name}, args...))
		return nil, nil
	})

	restarted, err := restartServiceForOS("linux")
	if err != nil || !restarted {
		t.Fatalf("restartServiceForOS(linux) = (%v, %v), want (true, nil)", restarted, err)
	}
	want := [][]string{{"systemctl", "--user", "restart", "kira-antigravity.service"}}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %#v, want %#v", calls, want)
	}

	sentinel := errors.New("exit status 1")
	mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
		return []byte("Unit failed"), sentinel
	})
	restarted, err = restartServiceForOS("linux")
	if restarted || !errors.Is(err, sentinel) {
		t.Fatalf("restartServiceForOS(linux) failure = (%v, %v), want (false, sentinel)", restarted, err)
	}
}

func TestRestartServiceMacOSLaunchAgent(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)
	plistPath := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
	if err := os.MkdirAll(filepath.Dir(plistPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(plistPath, []byte("<plist/>"), 0o644); err != nil {
		t.Fatal(err)
	}
	uid := strconv.Itoa(os.Getuid())
	target := "gui/" + uid + "/" + launchAgentLabel

	t.Run("kickstart succeeds", func(t *testing.T) {
		var calls [][]string
		mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return nil, nil
		})
		restarted, err := restartServiceForOS("darwin")
		if err != nil || !restarted {
			t.Fatalf("restartServiceForOS(darwin) = (%v, %v)", restarted, err)
		}
		want := [][]string{{"launchctl", "kickstart", "-k", target}}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})

	t.Run("falls back to bootout and bootstrap", func(t *testing.T) {
		var calls [][]string
		mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(args) > 0 && args[0] == "kickstart" {
				return []byte("service not loaded"), errors.New("exit status 113")
			}
			return nil, nil
		})
		restarted, err := restartServiceForOS("darwin")
		if err != nil || !restarted {
			t.Fatalf("restartServiceForOS(darwin) = (%v, %v)", restarted, err)
		}
		want := [][]string{
			{"launchctl", "kickstart", "-k", target},
			{"launchctl", "bootout", "gui/" + uid, plistPath},
			{"launchctl", "bootstrap", "gui/" + uid, plistPath},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})

	t.Run("falls back to unload and load", func(t *testing.T) {
		var calls [][]string
		mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if len(args) > 0 && (args[0] == "kickstart" || args[0] == "bootstrap") {
				return []byte("failed"), errors.New("exit status 5")
			}
			return nil, nil
		})
		restarted, err := restartServiceForOS("darwin")
		if err != nil || !restarted {
			t.Fatalf("restartServiceForOS(darwin) = (%v, %v)", restarted, err)
		}
		want := [][]string{
			{"launchctl", "kickstart", "-k", target},
			{"launchctl", "bootout", "gui/" + uid, plistPath},
			{"launchctl", "bootstrap", "gui/" + uid, plistPath},
			{"launchctl", "unload", plistPath},
			{"launchctl", "load", plistPath},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})
}

func TestRestartServiceWindowsStartup(t *testing.T) {
	home := t.TempDir()
	appData := filepath.Join(home, "AppData")
	t.Setenv("APPDATA", appData)
	vbsPath := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "kira-antigravity.vbs")
	if err := os.MkdirAll(filepath.Dir(vbsPath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vbsPath, []byte("Set WshShell = CreateObject(\"WScript.Shell\")\r\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	wantTaskkill := []string{"taskkill", "/F", "/FI", "PID ne " + strconv.Itoa(os.Getpid()), "/IM", "kira-antigravity.exe"}

	t.Run("stops existing process then launches startup script", func(t *testing.T) {
		var calls [][]string
		mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return nil, nil
		})
		mockServiceStarter(t, func(name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...))
			return nil
		})

		restarted, err := restartServiceForOS("windows")
		if err != nil || !restarted {
			t.Fatalf("restartServiceForOS(windows) = (%v, %v), want (true, nil)", restarted, err)
		}
		want := [][]string{
			wantTaskkill,
			{"wscript.exe", vbsPath},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})

	t.Run("launches startup script even when taskkill finds no running process", func(t *testing.T) {
		var calls [][]string
		mockServiceRunner(t, func(name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			return []byte("INFO: No tasks are running which match the specified criteria."), errors.New("exit status 128")
		})
		mockServiceStarter(t, func(name string, args ...string) error {
			calls = append(calls, append([]string{name}, args...))
			return nil
		})

		restarted, err := restartServiceForOS("windows")
		if err != nil || !restarted {
			t.Fatalf("restartServiceForOS(windows) = (%v, %v), want (true, nil)", restarted, err)
		}
		want := [][]string{
			wantTaskkill,
			{"wscript.exe", vbsPath},
		}
		if !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls = %#v, want %#v", calls, want)
		}
	})
}

func TestServiceInstalledForOS(t *testing.T) {
	home := t.TempDir()
	setServiceTestHome(t, home)
	appData := filepath.Join(home, "AppData")
	t.Setenv("APPDATA", appData)

	if serviceInstalledForOS("linux") {
		t.Fatal("linux should report false when unit is missing")
	}
	if serviceInstalledForOS("darwin") {
		t.Fatal("darwin should report false when plist is missing")
	}
	if serviceInstalledForOS("windows") {
		t.Fatal("windows should report false when startup script is missing")
	}
	if serviceInstalledForOS("plan9") {
		t.Fatal("unsupported OS should report false")
	}

	unit := filepath.Join(home, ".config", "systemd", "user", "kira-antigravity.service")
	plist := filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
	vbs := filepath.Join(appData, "Microsoft", "Windows", "Start Menu", "Programs", "Startup", "kira-antigravity.vbs")
	for _, p := range []string{unit, plist, vbs} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("ok"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, goos := range []string{"linux", "darwin", "windows"} {
		if !serviceInstalledForOS(goos) {
			t.Fatalf("serviceInstalledForOS(%s) = false, want true", goos)
		}
	}
}
