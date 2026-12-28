package db

import (
	"github.com/lyu-xg/terrace/internal/model"
	"testing"
)

func removeBridgeMigration(t *testing.T, d *Database) {
	removeWorkerAccessMigration(t, d)
	t.Helper()
	_, err := d.conn.Exec(`ALTER TABLE detached_turns DROP COLUMN bridge_state;
 ALTER TABLE detached_turns DROP COLUMN bridge_id; ALTER TABLE projects DROP COLUMN default_bridge_id;
 DROP TABLE bridge_controls;DROP TABLE bridge_workers;DROP TABLE bridge_pairings;DROP TABLE agent_bridges;DELETE FROM schema_migrations WHERE version=47`)
	check(t, err)
}
func TestBridgeMigrationAndRevocation(t *testing.T) {
	d := openTestDB(t)
	p, c := createProject(t, d)
	removeBridgeMigration(t, d)
	check(t, d.migrate())
	w, err := d.CreateThread(model.Thread{ProjectID: p.ID, ParentThreadID: &c.ID})
	check(t, err)
	pairing := model.BridgePairing{Name: "test", AllowedMode: "runner"}
	check(t, d.CreateBridgePairing("hash", pairing))
	if _, err = d.RedeemBridgePairing("hash", "agent", "key"); err == nil {
		t.Fatal("wrong mode")
	}
	id, err := d.RedeemBridgePairing("hash", "runner", "key")
	check(t, err)
	if _, err = d.RedeemBridgePairing("hash", "runner", "other"); err == nil {
		t.Fatal("code reused")
	}
	if err = d.AssignBridge(c.ID, id); err == nil {
		t.Fatal("coordinator assigned")
	}
	check(t, d.AssignBridge(w.ID, id))
	_, err = d.UpdateProject(p.ID, model.ProjectPatch{DefaultBridgeID: &id})
	check(t, err)
	for _, state := range []string{"unknown", "unsynced", "pending"} {
		_, err = d.conn.Exec("UPDATE bridge_workers SET sync_state=? WHERE thread_id=?", state, w.ID)
		check(t, err)
		check(t, d.AssignBridge(w.ID, ""))
		check(t, d.AssignBridge(w.ID, id))
	}
	ctl, err := d.AddBridgeControl(model.BridgeControl{BridgeID: id, TurnID: "turn", Kind: "stop"})
	check(t, err)
	check(t, d.AckBridgeControl(id, "turn", ctl.ID))
	check(t, d.RevokeBridge(id))
	b, err := d.GetBridge(id)
	check(t, err)
	equal(t, b.Status, "revoked")
	worker, err := d.GetBridgeWorker(w.ID)
	check(t, err)
	equal(t, worker.BridgeID, id)
	_, err = d.DeleteProject(p.ID)
	check(t, err)
	worker, err = d.GetBridgeWorker(w.ID)
	check(t, err)
	if worker != nil {
		t.Fatal("missing cascade")
	}
	var n int
	check(t, d.conn.QueryRow("SELECT count(*) FROM pragma_foreign_key_check").Scan(&n))
	equal(t, n, 0)
}
