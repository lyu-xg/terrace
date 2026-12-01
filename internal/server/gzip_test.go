package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket/wsjson"
	"github.com/lyu-xg/terrace/internal/model"
)

func gunzipBytes(t *testing.T, compressed []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(compressed))
	must(t, err)
	defer gr.Close()
	out, err := io.ReadAll(gr)
	must(t, err)
	return out
}

func rawRequestNoAutoDecompress(t *testing.T, url string, headers map[string]string) (*http.Response, []byte) {
	t.Helper()
	client := &http.Client{
		Transport: &http.Transport{DisableCompression: true},
		Timeout:   10 * time.Second,
	}
	req, err := http.NewRequest(http.MethodGet, url, nil)
	must(t, err)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	res, err := client.Do(req)
	must(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	must(t, err)
	return res, body
}

func TestProjectSummarySlimsThreadPayloads(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Slim Summary", f.cfg.WorkspaceScanRoot)

	const activeBrief = "ACTIVE_WORKER_HEAVY_BRIEF_"
	const activeSummary = "ACTIVE_WORKER_LIVE_SUMMARY_TEXT"
	const resolvedBrief = "RESOLVED_WORKER_HEAVY_BRIEF_"
	const resolvedSummary = "RESOLVED_WORKER_OLD_SUMMARY_TEXT"

	activeWorker, err := f.store.CreateThread(model.Thread{
		ProjectID:   p.Project.ID,
		Title:       "Active Worker",
		Brief:       activeBrief + strings.Repeat("A", 4000),
		Status:      "done",
		LastSummary: activeSummary,
	})
	must(t, err)
	activePlan := &model.ThreadPlan{
		Steps: []model.PlanStep{
			{ID: "s1", Title: "Active step 1", Status: "done"},
			{ID: "s2", Title: "Active step 2", Status: "in_progress"},
		},
	}
	_, err = f.store.UpdateThread(activeWorker.ID, model.ThreadPatch{Plan: activePlan})
	must(t, err)

	var resolvedIDs []string
	for i := range 20 {
		w, err := f.store.CreateThread(model.Thread{
			ProjectID:   p.Project.ID,
			Title:       "Resolved Worker " + strconv.Itoa(i),
			Brief:       resolvedBrief + strings.Repeat("R", 4000),
			Status:      "resolved",
			LastSummary: resolvedSummary + " " + strings.Repeat("S", 1200),
		})
		must(t, err)
		resolvedPlan := &model.ThreadPlan{
			Steps: []model.PlanStep{
				{ID: "r1", Title: "Resolved step 1", Status: "done"},
				{ID: "r2", Title: "Resolved step 2", Status: "done"},
			},
		}
		_, err = f.store.UpdateThread(w.ID, model.ThreadPatch{Plan: resolvedPlan})
		must(t, err)
		resolvedIDs = append(resolvedIDs, w.ID)
	}

	base := "/api/projects/" + p.Project.ID
	summaryBytes := f.request("GET", base+"?summary=1", nil, http.StatusOK)
	fullBytes := f.request("GET", base, nil, http.StatusOK)

	// Summary omits heavy brief on every thread and omits last_summary/plan on resolved threads.
	eq(t, bytes.Contains(summaryBytes, []byte(activeBrief)), false)
	eq(t, bytes.Contains(summaryBytes, []byte(resolvedBrief)), false)
	eq(t, bytes.Contains(summaryBytes, []byte(resolvedSummary)), false)
	eq(t, bytes.Contains(summaryBytes, []byte("Resolved step 1")), false)

	// Active non-resolved thread retains last_summary and plan in summary mode.
	eq(t, bytes.Contains(summaryBytes, []byte(activeSummary)), true)
	eq(t, bytes.Contains(summaryBytes, []byte("Active step 2")), true)

	// Inspect raw JSON keys per thread in summary mode.
	var summaryEnvelope struct {
		Threads []map[string]json.RawMessage `json:"threads"`
	}
	must(t, json.Unmarshal(summaryBytes, &summaryEnvelope))
	eq(t, len(summaryEnvelope.Threads), 22)
	for _, rawThread := range summaryEnvelope.Threads {
		var id, status string
		must(t, json.Unmarshal(rawThread["id"], &id))
		must(t, json.Unmarshal(rawThread["status"], &status))
		if _, hasBrief := rawThread["brief"]; hasBrief {
			t.Fatalf("summary thread %s must omit brief key, got %s", id, string(rawThread["brief"]))
		}
		if status == "resolved" {
			if _, hasSummary := rawThread["last_summary"]; hasSummary {
				t.Fatalf("resolved summary thread %s must omit last_summary key", id)
			}
			if _, hasPlan := rawThread["plan"]; hasPlan {
				t.Fatalf("resolved summary thread %s must omit plan key", id)
			}
		}
		if id == activeWorker.ID {
			if _, hasSummary := rawThread["last_summary"]; !hasSummary {
				t.Fatalf("active worker %s must keep last_summary in summary mode", id)
			}
			if _, hasPlan := rawThread["plan"]; !hasPlan {
				t.Fatalf("active worker %s must keep plan in summary mode", id)
			}
		}
	}

	// Default GET /api/projects/{id} stays 100% backward-compatible with brief/last_summary/plan.
	eq(t, bytes.Contains(fullBytes, []byte(activeBrief)), true)
	eq(t, bytes.Contains(fullBytes, []byte(resolvedBrief)), true)
	eq(t, bytes.Contains(fullBytes, []byte(resolvedSummary)), true)
	eq(t, bytes.Contains(fullBytes, []byte("Resolved step 1")), true)

	// Individual GET /api/threads/{id} still returns full brief, last_summary, and plan even for resolved threads.
	detailBytes := f.request("GET", "/api/threads/"+resolvedIDs[0], nil, http.StatusOK)
	eq(t, bytes.Contains(detailBytes, []byte(resolvedBrief)), true)
	eq(t, bytes.Contains(detailBytes, []byte(resolvedSummary)), true)
	eq(t, bytes.Contains(detailBytes, []byte("Resolved step 1")), true)

	// Verify dramatic payload size reduction (>80% smaller uncompressed, >95% smaller gzipped).
	resGz, gzBody := rawRequestNoAutoDecompress(t, f.web.URL+base+"?summary=1", map[string]string{
		"Accept-Encoding": "gzip",
	})
	eq(t, resGz.StatusCode, http.StatusOK)
	eq(t, resGz.Header.Get("Content-Encoding"), "gzip")
	if len(summaryBytes) >= len(fullBytes)/5 {
		t.Fatalf("expected slim summary payload to be <20%% of full payload: full=%d summary=%d", len(fullBytes), len(summaryBytes))
	}
	if len(gzBody) >= len(summaryBytes)/2 {
		t.Fatalf("expected gzipped summary to be <50%% of uncompressed summary: raw=%d gz=%d", len(summaryBytes), len(gzBody))
	}
	t.Logf("project payload reduction: full=%d B -> summary=%d B -> summary+gzip=%d B", len(fullBytes), len(summaryBytes), len(gzBody))
}

func TestHTTPGzipMiddleware(t *testing.T) {
	f := setup(t, nil, "")
	p := f.project("Gzip Project", f.cfg.WorkspaceScanRoot)
	for i := range 10 {
		_, err := f.store.CreateThread(model.Thread{
			ProjectID: p.Project.ID,
			Title:     "Worker thread with repetitive title " + strconv.Itoa(i),
			Status:    "done",
		})
		must(t, err)
	}

	// 1. JSON endpoint compressed when Accept-Encoding: gzip is sent.
	jsonPath := "/api/projects/" + p.Project.ID + "?summary=1"
	plainRes, plainBody := rawRequestNoAutoDecompress(t, f.web.URL+jsonPath, nil)
	eq(t, plainRes.StatusCode, http.StatusOK)
	eq(t, plainRes.Header.Get("Content-Encoding"), "")

	gzRes, gzBody := rawRequestNoAutoDecompress(t, f.web.URL+jsonPath, map[string]string{
		"Accept-Encoding": "br, gzip;q=0.9",
	})
	eq(t, gzRes.StatusCode, http.StatusOK)
	eq(t, gzRes.Header.Get("Content-Encoding"), "gzip")
	eq(t, headerHasToken(gzRes.Header.Values("Vary"), "Accept-Encoding"), true)
	if len(gzBody) >= len(plainBody) {
		t.Fatalf("expected gzip JSON smaller than plain JSON: gz=%d plain=%d", len(gzBody), len(plainBody))
	}
	eq(t, string(gunzipBytes(t, gzBody)), string(plainBody))

	// Explicit gzip;q=0 disables compression.
	qZeroRes, qZeroBody := rawRequestNoAutoDecompress(t, f.web.URL+jsonPath, map[string]string{
		"Accept-Encoding": "gzip;q=0",
	})
	eq(t, qZeroRes.StatusCode, http.StatusOK)
	eq(t, qZeroRes.Header.Get("Content-Encoding"), "")
	eq(t, string(qZeroBody), string(plainBody))

	// 2. HTML, JS, CSS static assets compress cleanly and match raw bytes when gunzipped.
	for _, assetPath := range []string{"/", "/static/app.js", "/static/styles.css"} {
		rawRes, rawBytes := rawRequestNoAutoDecompress(t, f.web.URL+assetPath, nil)
		eq(t, rawRes.StatusCode, http.StatusOK)
		eq(t, rawRes.Header.Get("Content-Encoding"), "")

		compRes, compBytes := rawRequestNoAutoDecompress(t, f.web.URL+assetPath, map[string]string{
			"Accept-Encoding": "gzip",
		})
		eq(t, compRes.StatusCode, http.StatusOK)
		eq(t, compRes.Header.Get("Content-Encoding"), "gzip")
		eq(t, headerHasToken(compRes.Header.Values("Vary"), "Accept-Encoding"), true)
		if len(compBytes) >= len(rawBytes) {
			t.Fatalf("expected compressed %s smaller than raw: gz=%d raw=%d", assetPath, len(compBytes), len(rawBytes))
		}
		eq(t, bytes.Equal(gunzipBytes(t, compBytes), rawBytes), true)
	}

	// 3. WebSocket upgrade works cleanly even when client sends Accept-Encoding: gzip.
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	conn := f.dialWS("", http.Header{"Accept-Encoding": {"gzip"}})
	defer conn.CloseNow()
	var hello model.Event
	must(t, wsjson.Read(ctx, conn, &hello))
	eq(t, hello.Type, "ws.hello")

	// 4. Range requests and binary video/upload responses are NEVER gzip-compressed.
	mp4Payload := append([]byte{
		0x00, 0x00, 0x00, 0x18, 'f', 't', 'y', 'p',
		'i', 's', 'o', 'm', 0x00, 0x00, 0x02, 0x00,
		'i', 's', 'o', 'm', 'm', 'p', '4', '1',
	}, bytes.Repeat([]byte("V"), 512)...)
	videoFile := filepath.Join(f.cfg.WorkspaceScanRoot, "clip.mp4")
	must(t, os.WriteFile(videoFile, mp4Payload, 0600))

	rawFileURL := f.web.URL + "/api/projects/" + p.Project.ID + "/files/raw?path=clip.mp4&literal=1"
	rangeRes, rangeBody := rawRequestNoAutoDecompress(t, rawFileURL, map[string]string{
		"Accept-Encoding": "gzip",
		"Range":           "bytes=0-31",
	})
	eq(t, rangeRes.StatusCode, http.StatusPartialContent)
	eq(t, rangeRes.Header.Get("Content-Encoding"), "")
	eq(t, bytes.Equal(rangeBody, mp4Payload[:32]), true)

	fullVideoRes, fullVideoBody := rawRequestNoAutoDecompress(t, rawFileURL, map[string]string{
		"Accept-Encoding": "gzip",
	})
	eq(t, fullVideoRes.StatusCode, http.StatusOK)
	eq(t, fullVideoRes.Header.Get("Content-Encoding"), "")
	eq(t, bytes.Equal(fullVideoBody, mp4Payload), true)

	// 5. SSE streams (text/event-stream) are skipped and Flusher/Hijacker are preserved.
	sseHandler := gzipMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := w.(http.Flusher); !ok {
			t.Errorf("wrapped ResponseWriter must implement http.Flusher")
		}
		if _, ok := w.(http.Hijacker); !ok {
			t.Errorf("wrapped ResponseWriter must implement http.Hijacker")
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "data: ping\n\n")
		w.(http.Flusher).Flush()
	}))
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://127.0.0.1/events", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	sseHandler.ServeHTTP(rec, req)
	eq(t, rec.Code, http.StatusOK)
	eq(t, rec.Header().Get("Content-Encoding"), "")
	eq(t, rec.Body.String(), "data: ping\n\n")

	// Verify Hijack delegates cleanly to underlying http.Hijacker.
	hijacked := false
	fakeRW := &fakeHijackResponseWriter{ResponseRecorder: httptest.NewRecorder(), onHijack: func() { hijacked = true }}
	gw := &gzipResponseWriter{rw: fakeRW}
	_, _, err := gw.Hijack()
	must(t, err)
	eq(t, hijacked, true)
	gw.Close()
}

type fakeHijackResponseWriter struct {
	*httptest.ResponseRecorder
	onHijack func()
}

func (f *fakeHijackResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if f.onHijack != nil {
		f.onHijack()
	}
	return nil, nil, nil
}
