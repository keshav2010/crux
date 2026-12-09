package api_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func getJSON(t *testing.T, url string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	return r.StatusCode, string(b)
}

func TestRunsEndpoints(t *testing.T) {
	ts := newServer(t, true)
	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"hello","stream":false}`)
	var ans struct {
		RunID string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil || ans.RunID == "" {
		t.Fatalf("ask should return its run ID: %v %+v", err, ans)
	}

	code, body := getJSON(t, ts.URL+"/v1/runs?agent=main&status=done")
	var list []struct {
		ID, Agent, Status, Requester string
		InputMessageID               string `json:"input_message_id"`
		OutputMessageID              string `json:"output_message_id"`
	}
	if err := json.Unmarshal([]byte(body), &list); err != nil || code != 200 || len(list) != 1 {
		t.Fatalf("runs = %d %s (%v)", code, body, err)
	}
	if r := list[0]; r.ID != ans.RunID || r.Agent != "main" || r.Status != "done" || r.Requester != "user" || r.InputMessageID == "" || r.OutputMessageID == "" {
		t.Errorf("run view = %+v", r)
	}
	if _, body := getJSON(t, ts.URL+"/v1/runs?status=running,queued"); strings.TrimSpace(body) != "[]" {
		t.Errorf("no run is active, got %s", body)
	}
	if code, _ := getJSON(t, ts.URL+"/v1/runs?status=bogus"); code != 400 {
		t.Errorf("bad status = %d, want 400", code)
	}
	if code, _ := getJSON(t, ts.URL+"/v1/runs?agent=nobody"); code != 404 {
		t.Errorf("unknown agent = %d, want 404", code)
	}

	code, body = getJSON(t, ts.URL+"/v1/runs/"+ans.RunID)
	if code != 200 || !strings.Contains(body, `"children":[]`) || !strings.Contains(body, `"agent":"main"`) {
		t.Errorf("get run = %d %s", code, body)
	}
	if code, _ := getJSON(t, ts.URL+"/v1/runs/run_nope"); code != 404 {
		t.Errorf("unknown run = %d, want 404", code)
	}
	if got := post(t, ts.URL+"/v1/runs/"+ans.RunID+"/cancel", token, "").StatusCode; got != http.StatusConflict {
		t.Errorf("cancelling a finished run = %d, want 409", got)
	}
	if got := post(t, ts.URL+"/v1/runs/run_nope/cancel", token, "").StatusCode; got != 404 {
		t.Errorf("cancelling an unknown run = %d, want 404", got)
	}
	if got := post(t, ts.URL+"/v1/runs/"+ans.RunID+"/cancel", "", "").StatusCode; got != http.StatusUnauthorized {
		t.Errorf("cancel without a token = %d, want 401", got)
	}
}

func TestEventsStreamsRunChanges(t *testing.T) {
	ts := newServer(t, true)
	req, _ := http.NewRequest("GET", ts.URL+"/v1/events", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	events := make(chan [2]string, 32)
	go func() {
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		var name string
		for sc.Scan() {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "event: "); ok {
				name = v
			} else if v, ok := strings.CutPrefix(line, "data: "); ok {
				events <- [2]string{name, v}
			}
		}
	}()
	next := func() [2]string {
		select {
		case e := <-events:
			return e
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for an event")
			return [2]string{}
		}
	}
	// A request that is not the stream's own must not be needed before the first event.
	go func() {
		req, _ := http.NewRequest("POST", ts.URL+"/v1/ask", strings.NewReader(`{"message":"hello","stream":false}`))
		req.Header.Set("Authorization", "Bearer "+token)
		if r, err := http.DefaultClient.Do(req); err == nil {
			r.Body.Close()
		}
	}()

	if e := next(); e[0] != "snapshot" || strings.TrimSpace(e[1]) != "[]" {
		t.Fatalf("first event = %v, want an empty snapshot", e)
	}
	var seen []string
	for len(seen) < 3 {
		e := next()
		if e[0] != "run" {
			t.Fatalf("event = %v", e)
		}
		var v struct{ Status, Agent string }
		json.Unmarshal([]byte(e[1]), &v)
		if v.Agent != "main" {
			t.Errorf("event should name the agent: %s", e[1])
		}
		seen = append(seen, v.Status)
	}
	if strings.Join(seen, ",") != "queued,running,running" && strings.Join(seen, ",") != "queued,running,done" {
		// running twice is the input message being recorded
		t.Errorf("statuses = %v", seen)
	}
}

func TestCancellingAQueuedAskIsReportedAsCancelled(t *testing.T) {
	ts := newServer(t, true)
	first := make(chan string, 1)
	go func() {
		first <- post2(ts.URL+"/v1/ask", `{"message":"`+strings.Repeat("alpha ", 600)+`","stream":false}`)
	}()
	pollRuns(t, ts.URL, "status=running", 1)

	second := make(chan string, 1)
	go func() { second <- post2(ts.URL+"/v1/ask", `{"message":"queued behind","stream":false}`) }()
	queued := pollRuns(t, ts.URL, "status=queued", 1)
	if got := post(t, ts.URL+"/v1/runs/"+queued[0]["id"].(string)+"/cancel", token, "").StatusCode; got != 202 {
		t.Fatalf("cancel = %d", got)
	}
	select {
	case got := <-second:
		if !strings.Contains(got, `"code":"cancelled"`) {
			t.Errorf("the cancelled ask should say so: %s", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the cancelled ask never returned")
	}
	run := pollRuns(t, ts.URL, "status=running", 1)
	post(t, ts.URL+"/v1/runs/"+run[0]["id"].(string)+"/cancel", token, "")
	select {
	case <-first:
	case <-time.After(3 * time.Second):
		t.Fatal("the stopped ask never returned")
	}
}
