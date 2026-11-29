package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func updateScheduleReq(key, body string) *http.Request {
	r := httptest.NewRequest(http.MethodPut, "/api/schedules/"+key, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	r.SetPathValue("key", key)
	return r
}

func TestUpdateSchedule(t *testing.T) {
	srv := newTestServer(t)
	srv.reloadSchedules()
	admin := &User{ID: 1, Username: "admin", Role: "admin", Level: roleAdmin}
	op := &User{ID: 2, Username: "op", Role: "operator", Level: roleOperator}

	if err := srv.handleUpdateSchedule(httptest.NewRecorder(), updateScheduleReq("system:prune", `{"spec":"0 5 * * *"}`), op); err == nil {
		t.Fatal("operator must not edit schedules")
	}
	if err := srv.handleUpdateSchedule(httptest.NewRecorder(), updateScheduleReq("system:prune", `{"spec":"not a cron"}`), admin); err == nil {
		t.Fatal("invalid cron must be rejected")
	}
	if err := srv.handleUpdateSchedule(httptest.NewRecorder(), updateScheduleReq("system:nope", `{"spec":"0 5 * * *"}`), admin); err == nil {
		t.Fatal("unknown key must be rejected")
	}
	if err := srv.handleUpdateSchedule(httptest.NewRecorder(), updateScheduleReq("cron:12345", `{"spec":"0 5 * * *"}`), admin); err == nil {
		t.Fatal("missing cron task must be rejected")
	}

	for key, setting := range scheduleSettings {
		if err := srv.handleUpdateSchedule(httptest.NewRecorder(), updateScheduleReq(key, `{"spec":"15 2 * * *"}`), admin); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		if got := srv.setting(setting, ""); got != "15 2 * * *" {
			t.Fatalf("%s: setting %s = %q", key, setting, got)
		}
		if srv.nextRun(key) == 0 {
			t.Fatalf("%s: not rescheduled", key)
		}
	}
}

func panelPolicies(t *testing.T, srv *Server) []string {
	t.Helper()
	rows, err := srv.db.Query(`SELECT schedule || '|' || keep_daily || '|' || encrypt || '|' || enabled FROM backup_policies WHERE source LIKE '%"panel"%'`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var v string
		_ = rows.Scan(&v)
		out = append(out, v)
	}
	return out
}

func TestMigratePanelBackup(t *testing.T) {
	// A fresh install turns the default legacy schedule into a 面板数据 policy.
	srv := newTestServer(t)
	if got := panelPolicies(t, srv); len(got) != 1 || got[0] != "0 3 * * *|14|0|1" {
		t.Fatalf("fresh install panel policies = %v", got)
	}
	if v := srv.setting("panel_backup_cron", "x"); v != "" {
		t.Fatalf("legacy setting not cleared: %q", v)
	}
	srv.reloadSchedules()
	if srv.nextRun("system:panel-backup") != 0 {
		t.Fatal("legacy schedule still registered")
	}

	// A custom legacy schedule carries over; running again is a no-op once cleared.
	_, _ = srv.db.Exec(`DELETE FROM backup_policies`)
	srv.setSetting("panel_backup_cron", "30 2 * * *")
	srv.migratePanelBackup()
	srv.migratePanelBackup()
	if got := panelPolicies(t, srv); len(got) != 1 || got[0] != "30 2 * * *|14|0|1" {
		t.Fatalf("migrated panel policies = %v", got)
	}

	// An existing panel policy is kept as is, without a duplicate.
	srv.setSetting("panel_backup_cron", "0 5 * * *")
	srv.migratePanelBackup()
	if got := panelPolicies(t, srv); len(got) != 1 || got[0] != "30 2 * * *|14|0|1" {
		t.Fatalf("existing panel policy changed: %v", got)
	}
	if v := srv.setting("panel_backup_cron", "x"); v != "" {
		t.Fatalf("legacy setting not cleared: %q", v)
	}
}
