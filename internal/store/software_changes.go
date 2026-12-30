package store

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"
)

// SoftwareChange is one package version appearing on or leaving a device.
type SoftwareChange struct {
	AgentID      string    `json:"agent_id"`
	Name         string    `json:"name"`
	Version      string    `json:"version"`
	Manufacturer string    `json:"manufacturer"`
	Scope        string    `json:"scope"`
	Change       string    `json:"change"` // added | removed
	ObservedAt   time.Time `json:"observed_at"`
}

// softwareEntry is one software item as the change log compares it.
type softwareEntry struct {
	Name         string `json:"n"`
	Version      string `json:"v"`
	Manufacturer string `json:"m,omitempty"`
	Scope        string `json:"s,omitempty"`
}

func (e softwareEntry) key() string { return e.Name + "\x00" + e.Version + "\x00" + e.Scope }

// completeSoftwareList returns a snapshot's software list when it can be
// compared with another: the agent reports software_total (so it is new
// enough to say when a list is incomplete) and the list is neither truncated
// nor missing a source. A failed or partial collection must never read as
// software having been removed.
func completeSoftwareList(data []byte) ([]softwareEntry, bool) {
	var inv struct {
		Software  *[]map[string]any `json:"software"`
		Total     *json.Number      `json:"software_total"`
		Truncated bool              `json:"software_truncated"`
		Partial   bool              `json:"software_partial"`
	}
	if len(data) == 0 || json.Unmarshal(data, &inv) != nil {
		return nil, false
	}
	if inv.Software == nil || inv.Total == nil || inv.Truncated || inv.Partial {
		return nil, false
	}
	out := make([]softwareEntry, 0, len(*inv.Software))
	for _, it := range *inv.Software {
		e := softwareEntry{
			Name: jsonText(it["name"]), Version: jsonText(it["version"]),
			Manufacturer: jsonText(it["manufacturer"]), Scope: jsonText(it["scope"]),
		}
		if e.Name != "" {
			out = append(out, e)
		}
	}
	return out, true
}

func jsonText(v any) string {
	s, _ := v.(string)
	return s
}

// diffSoftware compares two lists as multisets of (name, version, scope): the
// same app may be listed twice (a 32- and a 64-bit copy of one version), and
// one copy going away is a change.
func diffSoftware(prev, next []softwareEntry) (added, removed []softwareEntry) {
	count := make(map[string]int, len(prev))
	for _, e := range prev {
		count[e.key()]++
	}
	for _, e := range next {
		if count[e.key()] > 0 {
			count[e.key()]--
			continue
		}
		added = append(added, e)
	}
	for _, e := range prev {
		if count[e.key()] > 0 {
			count[e.key()]--
			removed = append(removed, e)
		}
	}
	return added, removed
}

// softwareBeforeSnapshot locks the device's inventory row and returns what
// recordSoftwareChanges needs of it before the snapshot is replaced: the
// software part of the current snapshot, and the list set aside if there is
// one. The row is created first when there is none, so that two first
// snapshots arriving together are compared one after the other as well.
func softwareBeforeSnapshot(ctx context.Context, tx pgx.Tx, agentID string) (current, setAside []byte, err error) {
	if _, err = tx.Exec(ctx, `INSERT INTO inventory (agent_id, data) VALUES ($1, '{}') ON CONFLICT (agent_id) DO NOTHING`, agentID); err != nil {
		return nil, nil, err
	}
	err = tx.QueryRow(ctx, `
		SELECT jsonb_build_object('software', data->'software', 'software_total', data->'software_total',
		           'software_truncated', COALESCE(data->'software_truncated', 'false'),
		           'software_partial', COALESCE(data->'software_partial', 'false')),
		       software_last_complete
		FROM inventory WHERE agent_id=$1 FOR UPDATE`, agentID).Scan(&current, &setAside)
	return current, setAside, err
}

// recordSoftwareChanges compares a new snapshot's software with the device's
// last complete list, inside the transaction that stores the snapshot, and
// writes what changed. current and setAside come from softwareBeforeSnapshot.
//
// The last complete list is normally the snapshot being replaced, so nothing
// is stored twice. Only when an incomplete snapshot replaces a complete one is
// the complete list set aside in software_last_complete, until the next
// complete snapshot has been compared with it. The first complete list writes
// no changes.
func recordSoftwareChanges(ctx context.Context, tx pgx.Tx, agentID string, current, setAside, nextData []byte) error {
	var prev []softwareEntry
	known := setAside != nil && json.Unmarshal(setAside, &prev) == nil
	if !known {
		prev, known = completeSoftwareList(current)
	}
	next, ok := completeSoftwareList(nextData)
	if !ok {
		if !known || setAside != nil {
			return nil
		}
		compact, err := json.Marshal(prev)
		if err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE inventory SET software_last_complete=$2 WHERE agent_id=$1`, agentID, compact)
		return err
	}
	if setAside != nil {
		if _, err := tx.Exec(ctx, `UPDATE inventory SET software_last_complete=NULL WHERE agent_id=$1`, agentID); err != nil {
			return err
		}
	}
	if !known {
		return nil // nothing to compare with yet: this list is the starting point
	}
	added, removed := diffSoftware(prev, next)
	if len(added)+len(removed) == 0 {
		return nil
	}
	var ids, names, versions, manufacturers, scopes, changes []string
	add := func(list []softwareEntry, change string) {
		for _, e := range list {
			ids = append(ids, newID())
			names = append(names, e.Name)
			versions = append(versions, e.Version)
			manufacturers = append(manufacturers, e.Manufacturer)
			scopes = append(scopes, e.Scope)
			changes = append(changes, change)
		}
	}
	add(removed, "removed")
	add(added, "added")
	_, err := tx.Exec(ctx, `
		INSERT INTO software_changes (id, agent_id, name, version, manufacturer, scope, change)
		SELECT id::uuid, $1, name, version, manufacturer, scope, change
		FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[])
		     AS c(id, name, version, manufacturer, scope, change)`,
		agentID, ids, names, versions, manufacturers, scopes, changes)
	return err
}

// SoftwareChanges returns a device's software changes, newest first.
func (s *Store) SoftwareChanges(ctx context.Context, agentID string, limit int) ([]SoftwareChange, error) {
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.pool.Query(ctx, `
		SELECT agent_id, name, version, manufacturer, scope, change, observed_at
		FROM software_changes WHERE agent_id = $1
		ORDER BY observed_at DESC, change, lower(name) LIMIT $2`, agentID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []SoftwareChange
	for rows.Next() {
		var c SoftwareChange
		if err := rows.Scan(&c.AgentID, &c.Name, &c.Version, &c.Manufacturer, &c.Scope, &c.Change, &c.ObservedAt); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// PurgeSoftwareChanges deletes changes older than days. Zero or less keeps
// everything.
func (s *Store) PurgeSoftwareChanges(ctx context.Context, now time.Time, days int) (int64, error) {
	if days <= 0 {
		return 0, nil
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM software_changes WHERE observed_at < $1`, now.AddDate(0, 0, -days))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}
