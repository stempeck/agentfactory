package claude

import (
	"strings"
	"testing"
)

func TestRemoteonlyGuardCommandHasHookPrefix(t *testing.T) {
	const want = "export PATH=\"$HOME/go/bin:$HOME/.local/bin:$HOME/bin:$PATH\" && af remoteonly guard"
	if RemoteonlyGuardCommand != want {
		t.Fatalf("RemoteonlyGuardCommand = %q, want %q", RemoteonlyGuardCommand, want)
	}
	if !strings.HasPrefix(RemoteonlyGuardCommand, guardHookPrefix) {
		t.Errorf("RemoteonlyGuardCommand lacks the hook PATH prefix %q", guardHookPrefix)
	}
	if !strings.HasSuffix(RemoteonlyGuardCommand, "af remoteonly guard") {
		t.Errorf("RemoteonlyGuardCommand does not end with the guard verb: %q", RemoteonlyGuardCommand)
	}

	// The shipped templates' own hook commands carry the same prefix, so the constant matches the
	// shape of the remote-only guard entry in them.
	cmds := settingsHookCommands(t, Autonomous, "PreToolUse")
	if len(cmds) == 0 {
		t.Fatal("autonomous template has no PreToolUse hook commands")
	}
	if !strings.HasPrefix(cmds[0], guardHookPrefix) {
		t.Errorf("template PreToolUse command %q does not share the hook prefix", cmds[0])
	}
}
