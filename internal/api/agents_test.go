package api

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/good-yellow-bee/blazelog/internal/models"
)

func TestAgentRoutes_AdminOnly(t *testing.T) {
	f := newAccessFixture(t)
	for _, route := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/agents"},
		{http.MethodPost, "/api/v1/agents"},
		{http.MethodPut, "/api/v1/agents/x/projects"},
		{http.MethodPost, "/api/v1/agents/x/key"},
		{http.MethodDelete, "/api/v1/agents/x"},
	} {
		for actor, want := range map[string]int{"": http.StatusUnauthorized, "op-a": http.StatusForbidden, "viewer-a": http.StatusForbidden} {
			if rec := f.do(route.method, route.path, actor, "{}"); rec.Code != want {
				t.Errorf("%s %s as %q: %d, want %d", route.method, route.path, actor, rec.Code, want)
			}
		}
	}
}

func TestAgentRoutes_Lifecycle(t *testing.T) {
	f := newAccessFixture(t)
	call := func(method, path, body string, want int, data any) {
		t.Helper()
		rec := f.do(method, "/api/v1/agents"+path, "admin", body)
		if rec.Code != want {
			t.Fatalf("%s %s %s: %d, want %d: %s", method, path, body, rec.Code, want, rec.Body)
		}
		if data != nil {
			if err := json.Unmarshal(rec.Body.Bytes(), &struct{ Data any }{data}); err != nil {
				t.Fatal(err)
			}
		}
	}
	type agent struct {
		ID         string   `json:"id"`
		ProjectIDs []string `json:"project_ids"`
		Key        string   `json:"key"`
	}
	works := func(key string) bool {
		a, err := f.store.Agents().GetByKeyHash(context.Background(), models.HashAgentKey(key))
		return err == nil && a != nil
	}

	call(http.MethodPost, "", `{"name":" ","project_ids":["proj-a"]}`, http.StatusBadRequest, nil)
	call(http.MethodPost, "", `{"name":"shop"}`, http.StatusBadRequest, nil)
	call(http.MethodPost, "", `{"name":"shop","project_ids":["nowhere"]}`, http.StatusBadRequest, nil)
	call(http.MethodPost, "", `not json`, http.StatusBadRequest, nil)

	var created agent
	call(http.MethodPost, "", `{"id":"running-1","name":"shop","project_ids":["proj-a"]}`, http.StatusCreated, &created)
	if created.ID != "running-1" || !works(created.Key) {
		t.Fatalf("created %+v", created)
	}
	call(http.MethodPost, "", `{"name":"shop","project_ids":["proj-a"]}`, http.StatusConflict, nil)

	call(http.MethodPut, "/running-1/projects", `{"project_ids":["proj-b","proj-a"]}`, http.StatusNoContent, nil)
	call(http.MethodPut, "/running-1/projects", `{"project_ids":[]}`, http.StatusBadRequest, nil)
	call(http.MethodPut, "/other/projects", `{"project_ids":["proj-a"]}`, http.StatusNotFound, nil)

	rec := f.do(http.MethodGet, "/api/v1/agents", "admin", "")
	if strings.Contains(rec.Body.String(), created.Key) || strings.Contains(rec.Body.String(), models.HashAgentKey(created.Key)) {
		t.Errorf("the list shows a key: %s", rec.Body)
	}
	var list []agent
	call(http.MethodGet, "", "", http.StatusOK, &list)
	if len(list) != 1 || !slices.Equal(list[0].ProjectIDs, []string{"proj-a", "proj-b"}) {
		t.Errorf("list %+v", list)
	}

	var renewed agent
	call(http.MethodPost, "/running-1/key", "", http.StatusOK, &renewed)
	if works(created.Key) || !works(renewed.Key) {
		t.Error("only the renewed key must work")
	}
	call(http.MethodDelete, "/running-1", "", http.StatusNoContent, nil)
	call(http.MethodDelete, "/running-1", "", http.StatusNotFound, nil)
	if works(renewed.Key) {
		t.Error("the key of a removed agent works")
	}
}
