//go:build integration

package mcpstore_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/stempeck/agentfactory/internal/issuestore"
	"github.com/stempeck/agentfactory/internal/issuestore/mcpstore"
)

// RL-9: the real store's Close differs from memstore's on an unknown id and on
// an empty re-close, so these cases are pinned here rather than in the shared
// contract. They pin the real store's behaviour as it is today.

func TestMCPStoreClose_UnknownIDSucceeds(t *testing.T) {
	store := newCloseSemanticsStore(t)
	if err := store.Close(context.Background(), "af-close-semantics-unknown", ""); err != nil {
		t.Fatalf("Close(unknown id) = %v, want nil (the real store closes nothing and reports success)", err)
	}
}

func TestMCPStoreClose_EmptyReasonErasesReason(t *testing.T) {
	ctx := context.Background()
	store := newCloseSemanticsStore(t)
	created, err := store.Create(ctx, issuestore.CreateParams{
		Title: "reclose", Type: issuestore.TypeTask, Assignee: "AF_ACTOR",
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	if err := store.Close(ctx, created.ID, "first"); err != nil {
		t.Fatalf("Close(first): %v", err)
	}
	if err := store.Close(ctx, created.ID, ""); err != nil {
		t.Fatalf("re-Close with empty reason: %v", err)
	}
	fetched, err := store.Get(ctx, created.ID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if fetched.CloseReason != "" {
		t.Errorf("CloseReason after empty re-close = %q, want empty (the real store writes '')", fetched.CloseReason)
	}
	if !fetched.Status.IsTerminal() {
		t.Errorf("Status = %q, want terminal", fetched.Status)
	}
}

// newCloseSemanticsStore provisions one real store the way TestMCPStoreContract
// does, including its Skip-locally / Fatal-under-AF_REQUIRE_REAL_STORE selector
// so a missing Python dependency can never turn this gate silently green in CI.
func newCloseSemanticsStore(t *testing.T) issuestore.Store {
	t.Helper()
	fail := t.Skipf
	if os.Getenv("AF_REQUIRE_REAL_STORE") == "1" {
		fail = t.Fatalf
	}
	if _, err := exec.LookPath("python3"); err != nil {
		fail("python3 not available")
	}
	if out, err := exec.Command("python3", "-c", "import aiohttp, sqlalchemy").CombinedOutput(); err != nil {
		fail("python3 missing server deps (aiohttp/sqlalchemy): %s", out)
	}

	factoryRoot := t.TempDir()
	if err := os.Symlink(filepath.Join(findRepoRoot(t), "py"), filepath.Join(factoryRoot, "py")); err != nil {
		t.Fatalf("symlink py/ into %s: %v", factoryRoot, err)
	}
	t.Cleanup(func() { terminateServer(factoryRoot) })

	store, err := mcpstore.New(factoryRoot, "")
	if err != nil {
		t.Fatalf("mcpstore.New(%s): %v", factoryRoot, err)
	}
	return store
}
