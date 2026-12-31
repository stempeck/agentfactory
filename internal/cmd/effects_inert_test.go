//go:build afinert

package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestInertBuildRecordsSignalAndRefusal(t *testing.T) {
	if !inertBuild {
		t.Fatal("inertBuild is false in the afinert build")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if exe, err = filepath.EvalSymlinks(exe); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(filepath.Dir(exe), "effects.log")
	var offset int64
	if fi, err := os.Stat(logPath); err == nil {
		offset = fi.Size()
	} else {
		t.Cleanup(func() { _ = os.Remove(logPath) })
	}

	child := exec.Command("sleep", "2")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	pid := child.Process.Pid
	// The parent resumes from vfork before execve has published the new argv.
	for deadline := time.Now().Add(time.Second); procCmdline(pid) == "" && time.Now().Before(deadline); {
		time.Sleep(5 * time.Millisecond)
	}
	if err := deliverSignal(pid, syscall.SIGKILL); err != nil {
		t.Errorf("deliverSignal: %v", err)
	}
	noteRefusalEffect([]string{"down", "--all"}, "vt-signals")
	if err := child.Wait(); err != nil {
		t.Errorf("the child did not exit by itself (%v): the inert build delivered a signal", err)
	}

	data, _ := os.ReadFile(logPath)
	var lines []map[string]any
	if int64(len(data)) > offset {
		for _, line := range bytes.Split(bytes.TrimSuffix(data[offset:], []byte("\n")), []byte("\n")) {
			var rec map[string]any
			if err := json.Unmarshal(line, &rec); err != nil {
				t.Fatalf("effects.log line is not JSON: %q", line)
			}
			lines = append(lines, rec)
		}
	}
	if len(lines) != 2 {
		t.Fatalf("effects.log gained %d lines, want a signal and a refusal: %v", len(lines), lines)
	}
	sig, ref := lines[0], lines[1]
	if sig["op"] != "signal" || sig["target_pid"] != float64(pid) || sig["signal"] != float64(syscall.SIGKILL) {
		t.Errorf("signal line = %v, want op signal for pid %d, signal %d", sig, pid, syscall.SIGKILL)
	}
	if cmdline, _ := sig["target_cmdline"].(string); !strings.Contains(cmdline, "sleep 2") {
		t.Errorf("signal line target_cmdline = %q, want the child's cmdline", cmdline)
	}
	if ref["op"] != "refusal" || ref["caller"] != "agent" || ref["signals"] != "vt-signals" {
		t.Errorf("refusal line = %v", ref)
	}
}
