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
