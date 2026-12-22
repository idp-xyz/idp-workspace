package dispatch

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"idp-workspace/internal/workspace"
)

// ADR-0001 D93: what a downstream calls its refusal is passed on when it is a code, idp-eer's lower-case ones too; anything else is its status.
func TestADownstreamsCodeIsACodeOrItsStatus(t *testing.T) {
	long := strings.Repeat("A", 64)
	for given, want := range map[string]string{
		"access_denied": "access_denied", "principal_actor_mismatch": "principal_actor_mismatch", "approval_state_conflict": "approval_state_conflict", // idp-eer's
		"CONFLICT": "CONFLICT", "surface.set_invalid": "surface.set_invalid", long: long,
		"": "HTTP_409", long + "A": "HTTP_409", "two words": "HTTP_409", "冲突": "HTTP_409", "a\nb": "HTTP_409", "CONFLICT\n": "HTTP_409", "http://db.internal:5432": "HTTP_409", "<b>": "HTTP_409",
		"eyJhbGciOiJub25l.eyJzdWIiOiJib2Ii.c2ln": "HTTP_409",
	} {
		raw, _ := json.Marshal(given)
		var got seen
		srv := fake(t, 409, fmt.Sprintf(`{"error":{"code":%s,"message":"m"}}`, raw), &got)
		d := &Dispatcher{EER: &Downstream{Name: "idp-eer", Endpoint: srv.URL, Auth: AuthForward}, EERTenant: "eer-t"}
		_, f := d.Dispatch(context.Background(), req(workspace.Target{Kind: workspace.TargetEERDecision, Decision: "approve"}, `{"executionId":"execution:9"}`))
		if f == nil || f.Code != "TARGET_REJECTED" || f.Message != "idp-eer answered 409 "+want {
			t.Errorf("%q: %v", given, f)
		}
	}
}
