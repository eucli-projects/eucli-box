package gateway

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	apperrors "eucli-box/pkg/errors"
	"eucli-box/pkg/types"
)

const testGatewayInterjectionPNG = "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mNk+A8AAQUBAScY42YAAAAASUVORK5CYII="

func TestRunInterjectionRoutesCRUDAndErrors(t *testing.T) {
	fakes := newGatewayFakes()
	now := time.Now().UTC()
	fakes.runtime.interjectionSnapshot = types.RunInterjectionQueueSnapshot{
		RunID:     "run-1",
		SessionID: "sess-1",
		Revision:  1,
		Items: []types.RunInterjectionItem{
			{ID: "inj-1", Message: "hello", CreatedAt: now},
		},
		UpdatedAt: now,
	}
	fakes.runtime.interjectionMutation = types.RunInterjectionMutationResult{
		RunID:     "run-1",
		SessionID: "sess-1",
		Item:      &types.RunInterjectionItem{ID: "inj-2", Message: "follow-up", CreatedAt: now},
		Revision:  2,
		Items: []types.RunInterjectionItem{
			{ID: "inj-1", Message: "hello", CreatedAt: now},
			{ID: "inj-2", Message: "follow-up", CreatedAt: now},
		},
		UpdatedAt: now,
	}
	system := newTestGateway(t, fakes)

	// GET queue
	getReq := httptest.NewRequest(http.MethodGet, "/api/runs/run-1/interjections", nil)
	getRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusOK {
		t.Fatalf("GET status = %d body=%s", getRec.Code, getRec.Body.String())
	}
	var snapResp struct {
		Data types.RunInterjectionQueueSnapshot `json:"data"`
	}
	if err := json.Unmarshal(getRec.Body.Bytes(), &snapResp); err != nil {
		t.Fatalf("decode GET response error = %v", err)
	}
	if snapResp.Data.RunID != "run-1" || len(snapResp.Data.Items) != 1 {
		t.Fatalf("snapshot = %#v", snapResp.Data)
	}

	// POST enqueue with text + attachment
	postBody := `{"message":"follow-up","attachments":[{"kind":"image","name":"a.png","dataUrl":"` + testGatewayInterjectionPNG + `"}]}`
	postReq := httptest.NewRequest(http.MethodPost, "/api/runs/run-1/interjections", strings.NewReader(postBody))
	postRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(postRec, postReq)
	if postRec.Code != http.StatusCreated {
		t.Fatalf("POST status = %d body=%s", postRec.Code, postRec.Body.String())
	}
	if fakes.runtime.lastEnqueuedRunID != "run-1" || fakes.runtime.lastEnqueuedReq.Message != "follow-up" || len(fakes.runtime.lastEnqueuedReq.Attachments) != 1 {
		t.Fatalf("enqueued call = run:%q req:%#v", fakes.runtime.lastEnqueuedRunID, fakes.runtime.lastEnqueuedReq)
	}

	// POST empty message & attachments -> 400
	badReq := httptest.NewRequest(http.MethodPost, "/api/runs/run-1/interjections", strings.NewReader(`{"message":"   "}`))
	badRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusBadRequest {
		t.Fatalf("empty POST status = %d, want 400 body=%s", badRec.Code, badRec.Body.String())
	}

	// DELETE single item
	delOneReq := httptest.NewRequest(http.MethodDelete, "/api/runs/run-1/interjections/inj-1", nil)
	delOneRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(delOneRec, delOneReq)
	if delOneRec.Code != http.StatusOK {
		t.Fatalf("DELETE single status = %d body=%s", delOneRec.Code, delOneRec.Body.String())
	}
	if fakes.runtime.lastRemovedInterjectionID != "inj-1" {
		t.Fatalf("removed id = %q", fakes.runtime.lastRemovedInterjectionID)
	}

	// DELETE clear queue
	delAllReq := httptest.NewRequest(http.MethodDelete, "/api/runs/run-1/interjections", nil)
	delAllRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(delAllRec, delAllReq)
	if delAllRec.Code != http.StatusOK {
		t.Fatalf("DELETE clear status = %d body=%s", delAllRec.Code, delAllRec.Body.String())
	}
	if fakes.runtime.lastClearedRunID != "run-1" {
		t.Fatalf("cleared run = %q", fakes.runtime.lastClearedRunID)
	}
}

func TestRunInterjectionRoutesErrorStatusMapping(t *testing.T) {
	cases := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
	}{
		{
			name:       "run_not_active maps to 409",
			err:        apperrors.Wrap("agent-runtime-system", "runtime.run_not_active", "run is no longer active", nil),
			wantStatus: http.StatusConflict,
			wantCode:   "runtime.run_not_active",
		},
		{
			name:       "interjection_unsupported maps to 409",
			err:        apperrors.Wrap("agent-runtime-system", "runtime.interjection_unsupported", "compact run does not accept interjections", nil),
			wantStatus: http.StatusConflict,
			wantCode:   "runtime.interjection_unsupported",
		},
		{
			name:       "not_found maps to 404",
			err:        apperrors.Wrap("agent-runtime-system", "runtime.not_found", "run was not found", nil),
			wantStatus: http.StatusNotFound,
			wantCode:   "runtime.not_found",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fakes := newGatewayFakes()
			fakes.runtime.interjectionErr = tc.err
			system := newTestGateway(t, fakes)

			req := httptest.NewRequest(http.MethodPost, "/api/runs/run-1/interjections", strings.NewReader(`{"message":"hi"}`))
			rec := httptest.NewRecorder()
			system.Handler().ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d body=%s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), tc.wantCode) {
				t.Fatalf("body = %s, want code %q", rec.Body.String(), tc.wantCode)
			}
		})
	}
}

func TestRunInterjectionQueueEventForwardedOverWebSocket(t *testing.T) {
	fakes := newGatewayFakes()
	system := newTestGateway(t, fakes)
	server := httptest.NewServer(system.Handler())
	defer server.Close()

	wsURL := "ws" + strings.TrimPrefix(server.URL, "http") + "/ws/events"
	conn, resp, err := websocket.DefaultDialer.Dial(wsURL, nil)
	if resp != nil {
		_ = resp.Body.Close()
	}
	if err != nil {
		t.Fatalf("Dial(/ws/events) error = %v", err)
	}
	defer func() { _ = conn.Close() }()

	now := time.Now().UTC()
	fakes.runtime.waitSubscribers(t, 1)
	fakes.runtime.publish(types.RunEvent{
		ID:        "evt-inj-1",
		RunID:     "run-1",
		Type:      types.RunEventTypeInterjectionQueueUpdated,
		CreatedAt: now,
		Payload: types.RunInterjectionQueueUpdate{
			RunID:     "run-1",
			RoleID:    "developer",
			SessionID: "sess-1",
			Action:    types.RunInterjectionActionReturned,
			Revision:  3,
			Items:     []types.RunInterjectionItem{},
			ReturnedItems: []types.ReturnedRunInterjection{
				{
					ID:          "inj-9",
					Message:     "return me",
					Attachments: []types.RunAttachment{{Kind: "image", Name: "shot.png", Mime: "image/png", DataURL: testGatewayInterjectionPNG}},
					CreatedAt:   now,
				},
			},
			Reason:    string(types.RunStatusCancelled),
			UpdatedAt: now,
		},
	})

	_ = conn.SetReadDeadline(time.Now().Add(2 * time.Second))
	var received map[string]any
	if err := conn.ReadJSON(&received); err != nil {
		t.Fatalf("ReadJSON() error = %v", err)
	}
	if received["type"] != types.RunEventTypeInterjectionQueueUpdated || received["runId"] != "run-1" {
		t.Fatalf("ws event = %#v", received)
	}
	payload, ok := received["payload"].(map[string]any)
	if !ok || payload["action"] != string(types.RunInterjectionActionReturned) {
		t.Fatalf("ws payload = %#v", received["payload"])
	}
}

func TestStartRunRouteReturnsInterjectedDeliveryAndMapsUnsupportedError(t *testing.T) {
	fakes := newGatewayFakes()
	now := time.Now().UTC()
	fakes.runtime.startState = &types.RunState{
		ID:           "run-1",
		RoleID:       "developer",
		SessionID:    "sess-1",
		Status:       types.RunStatusRunning,
		DeliveryMode: types.RunDeliveryModeInterjected,
		Interjection: &types.RunInterjectionMutationResult{
			RunID:     "run-1",
			SessionID: "sess-1",
			Item:      &types.RunInterjectionItem{ID: "inj-1", Message: "follow up", CreatedAt: now},
			Revision:  1,
			Items:     []types.RunInterjectionItem{{ID: "inj-1", Message: "follow up", CreatedAt: now}},
			UpdatedAt: now,
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
	system := newTestGateway(t, fakes)

	req := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(`{"roleId":"developer","sessionId":"sess-1","message":"follow up"}`))
	rec := httptest.NewRecorder()
	system.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /api/runs status = %d body=%s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Data types.RunState `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if resp.Data.ID != "run-1" || resp.Data.DeliveryMode != types.RunDeliveryModeInterjected || resp.Data.Interjection == nil || resp.Data.Interjection.Item == nil || resp.Data.Interjection.Item.ID != "inj-1" {
		t.Fatalf("response data = %#v", resp.Data)
	}

	fakes.runtime.startErr = apperrors.Wrap("agent-runtime-system", "runtime.interjection_unsupported", "compact run does not accept interjections", nil)
	badReq := httptest.NewRequest(http.MethodPost, "/api/runs", strings.NewReader(`{"roleId":"developer","sessionId":"sess-1","message":"hi"}`))
	badRec := httptest.NewRecorder()
	system.Handler().ServeHTTP(badRec, badReq)
	if badRec.Code != http.StatusConflict {
		t.Fatalf("unsupported interjection status = %d, want 409 body=%s", badRec.Code, badRec.Body.String())
	}
}
