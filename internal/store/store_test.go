package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"

	"github.com/nyaterminal/nyaterminal-desktop/internal/model"
	"github.com/nyaterminal/nyaterminal-desktop/internal/vault"
)

func TestDeleteCreatesEncryptedSynchronizationTombstone(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "server", Host: "example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Delete(ctx, connection.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetConnection(ctx, connection.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("deleted connection remains readable: %v", err)
	}
	deletions, err := s.ListDeletions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(deletions) != 1 ||
		deletions[0].EntityID != connection.ID ||
		deletions[0].EntityType != TypeConnection {
		t.Fatalf("unexpected deletion journal: %#v", deletions)
	}
}

func TestCommandSuggestionsIncludeGlobalHistory(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "server", Host: "example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, connection.ID, "ls -la", false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, connection.ID, "ls -la", false); err != nil {
		t.Fatal(err)
	}
	history, err := s.SuggestCommands(ctx, connection.ID, "ls", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Command != "ls -la" || history[0].UseCount != 2 {
		t.Fatalf("unexpected connection history: %#v", history)
	}
	var global model.CommandHistory
	if err := v.Get(ctx, TypeHistory, commandHistoryID("", "ls -la"), &global); err != nil {
		t.Fatal(err)
	}
	if global.ConnectionID != "" || global.Command != "ls -la" || global.UseCount != 2 {
		t.Fatalf("unexpected global history: %#v", global)
	}
}

func TestDeleteCommandHistoryRemovesCurrentAndGlobalOnly(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "server", Host: "example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.PutConnection(ctx, model.Connection{
		Name: "other", Host: "other.example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, connection.ID, "ls -la", false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, other.ID, "ls -la", false); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteCommandHistory(ctx, connection.ID, "ls -la"); err != nil {
		t.Fatal(err)
	}
	history, err := s.SuggestCommands(ctx, connection.ID, "ls", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 0 {
		t.Fatalf("deleted command still suggested for connection: %#v", history)
	}
	history, err = s.SuggestCommands(ctx, other.ID, "ls", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 1 || history[0].Command != "ls -la" || history[0].ConnectionID != other.ID {
		t.Fatalf("other connection history was not preserved: %#v", history)
	}
	var global model.CommandHistory
	if err := v.Get(ctx, TypeHistory, commandHistoryID("", "ls -la"), &global); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("global history was not deleted: %#v, err=%v", global, err)
	}
}

func TestListAndDeleteCommandHistoryRecords(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "server", Host: "example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, connection.ID, "alpha", false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddCommand(ctx, connection.ID, "beta", false); err != nil {
		t.Fatal(err)
	}
	history, err := s.ListCommandHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(history) != 4 {
		t.Fatalf("unexpected history count: %#v", history)
	}
	var alphaIDs []string
	for _, entry := range history {
		if entry.Command == "alpha" {
			alphaIDs = append(alphaIDs, entry.ID)
		}
	}
	if len(alphaIDs) != 2 {
		t.Fatalf("expected connection and global alpha records, got %#v", history)
	}
	if err := s.DeleteCommandHistoryRecords(ctx, alphaIDs); err != nil {
		t.Fatal(err)
	}
	history, err = s.ListCommandHistory(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range history {
		if entry.Command == "alpha" {
			t.Fatalf("alpha history was not deleted: %#v", history)
		}
	}
}

func TestPutConnectionTrimsRemark(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "server", Remark: "  primary bastion  ", Host: "example.test", Port: 22, Username: "root",
		Authentication: "agent", Encoding: "utf-8", CommandHistory: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	if connection.Remark != "primary bastion" {
		t.Fatalf("unexpected remark after save: %q", connection.Remark)
	}

	stored, err := s.GetConnection(ctx, connection.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Remark != "primary bastion" {
		t.Fatalf("unexpected persisted remark: %q", stored.Remark)
	}
}

func TestPutConnectionRDPDefaultsAndOptionalUsername(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)

	connection, err := s.PutConnection(ctx, model.Connection{
		Name: "workstation", Protocol: "RDP", Host: "10.0.0.5", Port: 3389,
	})
	if err != nil {
		t.Fatalf("RDP connection without username should be valid: %v", err)
	}
	if connection.Protocol != model.ProtocolRDP {
		t.Fatalf("protocol not normalized: %q", connection.Protocol)
	}
	if connection.RDPScreenMode != "fullscreen" {
		t.Fatalf("RDP screen mode default not applied: %q", connection.RDPScreenMode)
	}

	if _, err := s.PutConnection(ctx, model.Connection{
		Name: "bad", Protocol: "vnc", Host: "10.0.0.6", Port: 5900, Username: "root",
	}); err == nil {
		t.Fatal("expected unsupported protocol to be rejected")
	}

	if _, err := s.PutConnection(ctx, model.Connection{
		Name: "ssh-no-user", Host: "10.0.0.7", Port: 22,
	}); err == nil {
		t.Fatal("expected SSH connection without username to be rejected")
	}
}

func TestSettingsNormalizeTerminalThemeColors(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)
	err = s.PutSettings(ctx, model.Settings{
		Theme:               "dark",
		FontFamily:          "Cascadia Mono, monospace",
		FontSize:            14,
		TerminalThemePreset: "custom",
		TerminalThemeColors: model.TerminalThemeColors{
			Background: "#123456",
			Foreground: "oops",
		},
		LockAfterMinutes:      15,
		DisconnectOnLock:      false,
		AutoReconnect:         true,
		SyncCommandHistory:    false,
		SyncSecretsByDefault:  false,
		SensitiveCommandRules: []string{`(?i)secret=\S+`},
	})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if settings.TerminalThemeColors.Background != "#123456" {
		t.Fatalf("background was not preserved: %#v", settings.TerminalThemeColors)
	}
	if settings.TerminalThemeColors.Foreground != model.DefaultTerminalThemeColors().Foreground {
		t.Fatalf("invalid foreground was not normalized: %#v", settings.TerminalThemeColors)
	}
}

func TestDefaultSettingsEnableAutoReconnect(t *testing.T) {
	settings := model.DefaultSettings()
	if !settings.AutoReconnect {
		t.Fatal("auto reconnect should be enabled by default")
	}
	if settings.UpdateChannel != "" {
		t.Fatalf("default update channel should be unset for smart default, got %q", settings.UpdateChannel)
	}
}

func TestSettingsPersistAndValidateUpdateChannel(t *testing.T) {
	ctx := context.Background()
	v, err := vault.Open(filepath.Join(t.TempDir(), "vault.db"))
	if err != nil {
		t.Fatal(err)
	}
	closeVaultOnCleanup(t, v)
	if err := v.Initialize(ctx, "master password with enough entropy"); err != nil {
		t.Fatal(err)
	}
	s := New(v)

	settings := model.DefaultSettings()
	settings.UpdateChannel = "BETA"
	if err := s.PutSettings(ctx, settings); err != nil {
		t.Fatalf("PutSettings(BETA) failed: %v", err)
	}
	loaded, err := s.Settings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.UpdateChannel != "beta" {
		t.Fatalf("loaded UpdateChannel = %q, want beta", loaded.UpdateChannel)
	}

	settings.UpdateChannel = "nightly"
	if err := s.PutSettings(ctx, settings); err == nil {
		t.Fatal("expected invalid update channel to be rejected")
	}
}

func closeVaultOnCleanup(t *testing.T, v *vault.Vault) {
	t.Helper()
	t.Cleanup(func() {
		if err := v.Close(); err != nil {
			t.Errorf("close vault: %v", err)
		}
	})
}
