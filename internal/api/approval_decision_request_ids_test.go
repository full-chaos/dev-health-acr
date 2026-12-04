package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/full-chaos/dev-health-go/pep"

	"github.com/full-chaos/dev-health-acr/internal/auth"
)

// CHAOS-11212: one request id follows a web call into the approval decision;
// the decision id is logged next to it. Test ids are synthetic.

const (
	requestIDTestACR = "req_00112233445566778899aabbccddeeff"
	// requestIDTestPDP is "req_" plus the first 26 hex characters of the acr id.
	requestIDTestPDP = "req_00112233445566778899aabbcc"
)

// capturingPDP is a real pep client against a PDP that records the request ids it receives
// and answers an allow with a fixed decision id.
func capturingPDP(t *testing.T) (pep.Decider, func() []string) {
	t.Helper()
	var mu sync.Mutex
	var ids []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var body struct {
			Context struct {
				RequestID string `json:"request_id"`
			} `json:"context"`
		}
		_ = json.Unmarshal(raw, &body)
		mu.Lock()
		ids = append(ids, body.Context.RequestID)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(w, `{"allowed":true,"decision_id":"dec_EXAMPLE0000000000000000001","expires_at":%q,"obligations":{"tenant_scope":%q,"repository_scope":"organization"},"organization_id":%q,"policy_revision":42,"principal_id":"prn_EXAMPLE0000000000000001","reason_code":"allowed_by_role","schema_version":"authorization_decision.v1"}`,
			time.Now().UTC().Add(30*time.Second).Format(time.RFC3339), approvalTestOrg, approvalTestOrg)
	}))
	t.Cleanup(server.Close)
	client, err := pep.New(pep.Config{BaseURL: server.URL, AllowPlainHTTP: true, HTTPClient: server.Client(), ClientService: "dev-health-acr-api"})
	if err != nil {
		t.Fatal(err)
	}
	return client, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
}

// TestApprovalDecisionCarriesRequestID follows one request id through the real route into the
// PDP call and the log line.
func TestApprovalDecisionCarriesRequestID(t *testing.T) {
	decider, seen := capturingPDP(t)
	logs := &bytes.Buffer{}
	app, private, now := approvalDecisionAppMode(t, auth.ApprovalDecisionShadow, decider, slog.New(slog.NewJSONHandler(logs, nil)))
	approval := startApproval(t, app)
	request := deviceApprovalRequest(t, now, private, approval, "jti_request_id_1")
	request.Header.Set(auth.ApproverReferenceHeader, signApproverReference(t, private, now, request.Header.Get(auth.WebAssertionHeader)))
	request.Header.Set("X-Request-ID", requestIDTestACR)
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if got := response.Header().Get("X-Request-ID"); got != requestIDTestACR {
		t.Fatalf("response X-Request-ID = %q; want the id sent, %q", got, requestIDTestACR)
	}
	if got := seen(); len(got) != 1 || got[0] != requestIDTestPDP {
		t.Fatalf("PDP request ids = %v; want exactly [%s]", got, requestIDTestPDP)
	}
	line := decisionLogLine(t, logs)
	for field, want := range map[string]string{"request_id": requestIDTestACR, "pdp_request_id": requestIDTestPDP, "decision_id": "dec_EXAMPLE0000000000000000001"} {
		if line[field] != want {
			t.Fatalf("log %s = %v; want %q (line %v)", field, line[field], want, line)
		}
	}
	assertNoCredentialShape(t, logs.String())
}

// TestApprovalDecisionACRRequestIDIsRefusedByThePDPPattern pins why the PDP id is derived: the
// full acr id fails the pinned pep client's own request id check, and nothing is sent.
func TestApprovalDecisionACRRequestIDIsRefusedByThePDPPattern(t *testing.T) {
	decider, seen := capturingPDP(t)
	acr := decider.Decide(t.Context(), pdpApprovalRequest(requestIDTestACR))
	if acr.Allowed() || acr.Reason() != pep.ReasonInvalidRequest || len(seen()) != 0 {
		t.Fatalf("acr id: allowed=%v reason=%q sent=%v; want a local invalid_request and nothing sent", acr.Allowed(), acr.Reason(), seen())
	}
	derived := decider.Decide(t.Context(), pdpApprovalRequest(requestIDTestPDP))
	if got := seen(); !derived.Allowed() || len(got) != 1 || got[0] != requestIDTestPDP {
		t.Fatalf("derived id: allowed=%v sent=%v; want the pinned client to accept and send it", derived.Allowed(), got)
	}
}

// TestApprovalRouteReplacesAnUnparsableRequestID pins today's acr behavior that web must meet:
// a UUID X-Request-ID is not kept.
func TestApprovalRouteReplacesAnUnparsableRequestID(t *testing.T) {
	const uuid = "9b1deb4d-3b7d-4bad-9bdd-2b0d7b3dcb6d"
	decider, _ := capturingPDP(t)
	app, private, now := approvalDecisionAppMode(t, auth.ApprovalDecisionShadow, decider, nil)
	request := deviceApprovalRequest(t, now, private, startApproval(t, app), "jti_request_id_2")
	request.Header.Set("X-Request-ID", uuid)
	response := httptest.NewRecorder()

	app.Handler().ServeHTTP(response, request)

	if got := response.Header().Get("X-Request-ID"); got == uuid || !regexp.MustCompile(`^req_[0-9a-f]{32}$`).MatchString(got) {
		t.Fatalf("response X-Request-ID = %q; want a minted req_ id, not the UUID", got)
	}
}

func pdpApprovalRequest(id string) pep.Request {
	return pep.Request{PrincipalReference: strings.Join([]string{"eyJhbGciOiJFZERTQSJ9", "eyJzdWIiOiJ1c2VyIn0", "c2lnbmF0dXJlLXNpZ25hdHVyZQ"}, "."),
		Action: "acr.credential.issue", ResourceType: "organization", ResourceKey: approvalTestOrg, OrganizationID: approvalTestOrg, RequestID: id}
}

func decisionLogLine(t *testing.T, logs *bytes.Buffer) map[string]any {
	t.Helper()
	for _, raw := range strings.Split(logs.String(), "\n") {
		var line map[string]any
		if json.Unmarshal([]byte(raw), &line) == nil && line["msg"] == "device approval decision" {
			return line
		}
	}
	t.Fatalf("no device approval decision log line in %q", logs.String())
	return nil
}

var credentialShape = regexp.MustCompile(`eyJ[A-Za-z0-9_-]{10,}|(?i:bearer\s+\S{8,})`)

func assertNoCredentialShape(t *testing.T, logText string) {
	t.Helper()
	if found := credentialShape.FindString(logText); found != "" {
		t.Fatalf("log holds a credential shape: %.12q", found)
	}
}
