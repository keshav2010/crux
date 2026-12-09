package api_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

func patch(t *testing.T, url, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("PATCH", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return r.StatusCode, sb.String()
}

type agentJSON struct {
	ID         string `json:"id"`
	Delegation struct {
		Enabled bool     `json:"enabled"`
		Allow   []string `json:"allow"`
	} `json:"delegation"`
}

func getAgentJSON(t *testing.T, base, ref string) agentJSON {
	t.Helper()
	code, body := getJSON(t, base+"/v1/agents/"+ref)
	var a agentJSON
	if code != 200 || json.Unmarshal([]byte(body), &a) != nil {
		t.Fatalf("get agent %s = %d %s", ref, code, body)
	}
	return a
}

func TestDelegationSettingsAreValidated(t *testing.T) {
	ts := newServer(t, true)
	if a := getAgentJSON(t, ts.URL, "main"); a.Delegation.Enabled || a.Delegation.Allow == nil || len(a.Delegation.Allow) != 0 {
		t.Errorf("delegation must start off with an empty list: %+v", a.Delegation)
	}
	if got := post(t, ts.URL+"/v1/agents", token, `{"name":"coder","model":"stub/echo"}`).StatusCode; got != 201 {
		t.Fatalf("create coder = %d", got)
	}
	coder := getAgentJSON(t, ts.URL, "coder")

	if code, body := patch(t, ts.URL+"/v1/agents/main", `{"delegation":{"enabled":true,"allow":["coder"]}}`); code != 200 {
		t.Fatalf("patch = %d %s", code, body)
	}
	if a := getAgentJSON(t, ts.URL, "main"); !a.Delegation.Enabled || len(a.Delegation.Allow) != 1 || a.Delegation.Allow[0] != coder.ID {
		t.Errorf("names must be stored as IDs: %+v", a.Delegation)
	}
	for name, body := range map[string]string{
		"unknown agent": `{"delegation":{"enabled":true,"allow":["nobody"]}}`,
		"itself":        `{"delegation":{"enabled":true,"allow":["main"]}}`,
	} {
		if code, _ := patch(t, ts.URL+"/v1/agents/main", body); code != 400 {
			t.Errorf("%s: status %d, want 400", name, code)
		}
	}
	if code, _ := patch(t, ts.URL+"/v1/agents/main", `{"persona":"changed"}`); code != 200 {
		t.Fatal("patching something else must work")
	}
	if a := getAgentJSON(t, ts.URL, "main"); !a.Delegation.Enabled || len(a.Delegation.Allow) != 1 {
		t.Errorf("a patch without delegation must leave it alone: %+v", a.Delegation)
	}
	if got := post(t, ts.URL+"/v1/agents", token, `{"name":"x","model":"stub/echo","delegation":{"enabled":true,"allow":["coder"]}}`).StatusCode; got != 201 {
		t.Errorf("create with delegation = %d", got)
	}
	// Deleting an agent removes it from every allowlist.
	req, _ := http.NewRequest("DELETE", ts.URL+"/v1/agents/coder", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	if r, err := http.DefaultClient.Do(req); err != nil || r.StatusCode != 200 {
		t.Fatalf("delete coder: %v %v", r, err)
	}
	if a := getAgentJSON(t, ts.URL, "main"); len(a.Delegation.Allow) != 0 {
		t.Errorf("a deleted agent must leave the allowlists: %+v", a.Delegation)
	}
}

func pollRuns(t *testing.T, base, query string, want int) []map[string]any {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		_, body := getJSON(t, base+"/v1/runs?"+query)
		var rs []map[string]any
		_ = json.Unmarshal([]byte(body), &rs)
		if len(rs) == want {
			return rs
		}
		if time.Now().After(deadline) {
			t.Fatalf("runs?%s: want %d, last %s", query, want, body)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestDelegationOverTheAPI(t *testing.T) {
	ts := newServer(t, true)
	post(t, ts.URL+"/v1/agents", token, `{"name":"coder","model":"stub/echo"}`)
	patch(t, ts.URL+"/v1/agents/main", `{"delegation":{"enabled":true,"allow":["coder"]}}`)

	resp := post(t, ts.URL+"/v1/ask", token, `{"message":"delegate to coder: write hello","stream":false}`)
	var ans struct {
		Content string `json:"content"`
		RunID   string `json:"run_id"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&ans); err != nil || !strings.Contains(ans.Content, "delegation finished. Reply from coder:\necho: write hello") {
		t.Fatalf("ask: %v %+v", err, ans)
	}

	kids := pollRuns(t, ts.URL, "parent="+ans.RunID, 1)
	if kids[0]["agent"] != "coder" || kids[0]["requester_name"] != "main" || kids[0]["task"] != "write hello" || kids[0]["status"] != "done" {
		t.Errorf("child run = %+v", kids[0])
	}
	if _, body := getJSON(t, ts.URL+"/v1/runs/"+ans.RunID); !strings.Contains(body, kids[0]["id"].(string)) {
		t.Errorf("the parent should list its child: %s", body)
	}

	// coder's chat shows who sent the task.
	_, body := getJSON(t, ts.URL+"/v1/agents/coder/messages")
	var msgs []struct {
		Role, Content, Source string
		SourceName            string `json:"source_name"`
		RunID                 string `json:"run_id"`
	}
	if err := json.Unmarshal([]byte(body), &msgs); err != nil || len(msgs) != 2 {
		t.Fatalf("coder's messages = %s", body)
	}
	if m := msgs[0]; m.Role != "user" || m.Content != "write hello" || m.SourceName != "main" || !strings.HasPrefix(m.Source, "agent:") || m.RunID != kids[0]["id"] {
		t.Errorf("task message = %+v", m)
	}
	// and main's chat has the note about the hand-off.
	if _, body := getJSON(t, ts.URL+"/v1/agents/main/messages"); !strings.Contains(body, "Asked agent coder: write hello") {
		t.Errorf("main's chat should note the delegation: %s", body)
	}
}

func TestApprovingAndRejectingOverTheAPI(t *testing.T) {
	ts := newServer(t, true)
	post(t, ts.URL+"/v1/agents", token, `{"name":"coder","model":"stub/echo"}`)
	post(t, ts.URL+"/v1/agents", token, `{"name":"writer","model":"stub/echo"}`)
	patch(t, ts.URL+"/v1/agents/main", `{"delegation":{"enabled":true}}`) // may delegate, to nobody yet

	ask := func(msg string) chan string {
		out := make(chan string, 1)
		go func() {
			resp := post2(ts.URL+"/v1/ask", `{"message":"`+msg+`","stream":false}`)
			out <- resp
		}()
		return out
	}

	// Approve and remember: the next delegation to coder needs no approval.
	first := ask("delegate to coder: one")
	pending := pollRuns(t, ts.URL, "status=awaiting_approval", 1)
	if pending[0]["task"] != "one" || pending[0]["agent"] != "coder" {
		t.Errorf("pending = %+v", pending[0])
	}
	id := pending[0]["id"].(string)
	if got := post(t, ts.URL+"/v1/runs/"+id+"/approve", token, `{"remember":true}`).StatusCode; got != 202 {
		t.Fatalf("approve = %d", got)
	}
	if got := <-first; !strings.Contains(got, "Reply from coder") {
		t.Errorf("after approval: %s", got)
	}
	if got := post(t, ts.URL+"/v1/runs/"+id+"/approve", token, "").StatusCode; got != http.StatusConflict {
		t.Errorf("approving twice = %d, want 409", got)
	}
	if a := getAgentJSON(t, ts.URL, "main"); len(a.Delegation.Allow) != 1 {
		t.Errorf("remember should have added coder: %+v", a.Delegation)
	}
	if got := <-ask("delegate to coder: two"); !strings.Contains(got, "Reply from coder") {
		t.Errorf("a remembered agent must not need approval: %s", got)
	}

	// Reject writer: the caller is told and nothing is added.
	second := ask("delegate to writer: three")
	pending = pollRuns(t, ts.URL, "status=awaiting_approval", 1)
	if got := post(t, ts.URL+"/v1/runs/"+pending[0]["id"].(string)+"/reject", token, "").StatusCode; got != 202 {
		t.Fatalf("reject = %d", got)
	}
	if got := <-second; !strings.Contains(got, "declined") {
		t.Errorf("after rejection: %s", got)
	}
	if a := getAgentJSON(t, ts.URL, "main"); len(a.Delegation.Allow) != 1 {
		t.Errorf("a rejected agent must not be remembered: %+v", a.Delegation)
	}
	if got := post(t, ts.URL+"/v1/runs/run_nope/approve", token, "").StatusCode; got != 404 {
		t.Errorf("approve unknown = %d, want 404", got)
	}
	if got := post(t, ts.URL+"/v1/runs/run_nope/reject", token, "").StatusCode; got != 404 {
		t.Errorf("reject unknown = %d, want 404", got)
	}
}

// post2 posts without a testing.T so it can run in a goroutine, and returns the body.
func post2(url, body string) string {
	req, _ := http.NewRequest("POST", url, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	r, err := http.DefaultClient.Do(req)
	if err != nil {
		return err.Error()
	}
	defer r.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := r.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return sb.String()
}
