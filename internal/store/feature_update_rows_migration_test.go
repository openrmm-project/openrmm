package store

import (
	"context"
	"os"
	"testing"

	"github.com/google/uuid"
)

// Migration 058 on the data it was written for: KB5143579 approved for every
// device while the December security update and Windows 11 26H2 shared its row.
func TestFeatureUpdateRowsMigrationIntegration(t *testing.T) {
	databaseURL := os.Getenv("RMM_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("RMM_TEST_DATABASE_URL not set")
	}
	ctx := context.Background()
	st := newMigrationTestStore(t, databaseURL)
	for _, m := range migrations {
		if m.version == 58 {
			break
		}
		if _, err := st.pool.Exec(ctx, m.sql); err != nil {
			t.Fatalf("migration %d: %v", m.version, err)
		}
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	agent := uuid.NewString()
	exec(`INSERT INTO agents (id, hostname, os, arch, token_hash) VALUES ($1, 'w1', 'windows', 'amd64', 'x')`, agent)
	patch := func(kb, title, class string) string {
		t.Helper()
		id := uuid.NewString()
		exec(`INSERT INTO patches (id, os, identifier, title, classification, kb) VALUES ($1, 'windows', $2, $3, $4, $2)`, id, kb, title, class)
		return id
	}
	approve := func(patchID, scopeType, scopeID, decision, source string) {
		t.Helper()
		exec(`INSERT INTO patch_approvals (id, patch_id, scope_type, scope_id, decision, source, actor) VALUES ($1,$2,$3,$4,$5,$6,'t')`,
			uuid.NewString(), patchID, scopeType, scopeID, decision, source)
	}
	shared := patch("KB5143579", "Windows 11, version 26H2", "other")
	approve(shared, "", "", "approve", "manual")
	approve(shared, "agent", agent, "approve", "policy")
	exec(`INSERT INTO agent_patches (agent_id, patch_id, status) VALUES ($1, $2, 'approved')`, agent, shared)
	exec(`INSERT INTO device_events (agent_id, kind, title, detail, created_at) VALUES
		($1, 'patch_installed', '2026-12 Security Update (KB5143579) (26200.10251)', '{"identifier":"KB5143579"}', '2026-12-20 01:00Z'),
		($1, 'patch_installed', 'Windows 11, version 26H2', '{"identifier":"KB5143579"}', '2026-12-22 01:00Z')`, agent)
	// A later report put the security update's title on the row.
	retitled := patch("KB5132061", "2026-11 Security Update (KB5132061)", "security")
	approve(retitled, "", "", "decline", "manual")
	exec(`INSERT INTO device_events (agent_id, kind, title, detail) VALUES ($1, 'patch_failed', 'Windows 11, version 26H2', '{"identifier":"KB5132061"}')`, agent)
	// The same, but approved: the person approved what read as the security update.
	misread := patch("KB5140001", "2026-10 Security Update (KB5140001)", "security")
	approve(misread, "", "", "approve", "manual")
	exec(`INSERT INTO device_events (agent_id, kind, title, detail) VALUES ($1, 'patch_failed', 'Windows 11, version 26H2', '{"identifier":"KB5140001"}')`, agent)
	exec(`INSERT INTO agent_patches (agent_id, patch_id, status) VALUES ($1, $2, 'approved')`, agent, misread)
	undecided := patch("KB5135566", "Windows 11, version 26H2", "other")
	exec(`UPDATE patches SET first_seen=now()-interval '18 days' WHERE id=$1`, undecided)
	monthly := patch("KB5129195", "2026-12 Cumulative Update for Windows 11, version 26H2", "security")
	approve(monthly, "agent", agent, "approve", "policy")

	tx, err := st.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, migrationV58SQL); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	rows := func(kb string) string {
		t.Helper()
		var out string
		if err := st.pool.QueryRow(ctx, `SELECT string_agg(r, ' | ' ORDER BY r) FROM (
			SELECT p.classification || ' "' || p.title || '"' || COALESCE((SELECT string_agg(' ' || pa.source || ' ' || pa.decision || '@' || pa.scope_type, '' ORDER BY pa.scope_type)
			  FROM patch_approvals pa WHERE pa.patch_id = p.id), '') AS r FROM patches p WHERE p.identifier=$1) x`, kb).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	for kb, want := range map[string]string{
		"KB5143579": `other "" manual approve@ policy approve@agent | upgrade "Windows 11, version 26H2" manual approve@`,
		"KB5132061": `other "" manual decline@ | upgrade "Windows 11, version 26H2" manual decline@`,
		"KB5140001": `other "" manual approve@ | upgrade "Windows 11, version 26H2"`,
		"KB5135566": `other "" | upgrade "Windows 11, version 26H2"`,
		"KB5129195": `security "2026-12 Cumulative Update for Windows 11, version 26H2" policy approve@agent`,
	} {
		if got := rows(kb); got != want {
			t.Errorf("%s:\n got %s\nwant %s", kb, got, want)
		}
	}
	// A patch policy's delay for the ordinary update goes on from when it began.
	var sameDay bool
	if err := st.pool.QueryRow(ctx, `SELECT count(*)=2 AND count(DISTINCT first_seen)=1 AND min(first_seen) < now()-interval '17 days' FROM patches WHERE identifier='KB5135566'`).Scan(&sameDay); err != nil || !sameDay {
		t.Errorf("both KB5135566 rows first seen 18 days ago = %v, %v", sameDay, err)
	}
	for _, id := range []string{shared, retitled, misread, undecided} {
		var class string
		if err := st.pool.QueryRow(ctx, `SELECT classification FROM patches WHERE id=$1`, id).Scan(&class); err != nil || class != "upgrade" {
			t.Errorf("row %s = %q, %v; want the existing row to stay the feature update", id, class, err)
		}
	}
	// The feature update a person approved for every device still installs, and
	// no other.
	_, featureUpdates, err := st.ClaimApprovedPatches(ctx, agent, nil)
	if err != nil || len(featureUpdates.Identifiers) != 1 || featureUpdates.Identifiers[0] != "KB5143579" {
		t.Fatalf("claim = %v, %v; want KB5143579", featureUpdates, err)
	}
}
