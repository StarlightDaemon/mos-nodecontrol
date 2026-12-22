package inventory

import (
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

func testSession(id, role, marker string) string {
	b, _ := json.Marshal(map[string]any{"id": id, "username": "example", "role": role, "exp": time.Now().Add(time.Hour).Unix(), "marker": marker})
	return "synthetic." + base64.RawURLEncoding.EncodeToString(b) + ".test"
}

func TestAdministratorProofSurvivesOnlyTheSameAccount(t *testing.T) {
	status := 200
	var during func()
	a := WithTransport("http://127.0.0.1/api/v1", roundTrip(func(r *http.Request) (*http.Response, error) {
		if during != nil {
			during()
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader("[]"))}, nil
	}))
	use := func(id, role, marker string) {
		t.Helper()
		if err := a.UseSession(testSession(id, role, marker)); err != nil {
			t.Fatal(err)
		}
	}
	check := func(request string, want bool) string {
		t.Helper()
		proof, err := a.AdministratorProof(t.Context(), request)
		if (err == nil) != want || want && len(proof) != 64 || !want && proof != "" || strings.Contains(proof, "example") {
			t.Fatal("unexpected authority result")
		}
		return proof
	}
	check("first", false)
	if err := a.Unlock("static-fixture"); err != nil {
		t.Fatal(err)
	}
	check("first", false)
	use("1", "member", "a")
	check("first", false)
	use("1", "admin", "a")
	initial := check("first", true)
	check("", false)
	if initial == check("second", true) {
		t.Fatal("stable account fingerprint across tasks")
	}
	use("1", "admin", "b")
	if initial != check("first", true) {
		t.Fatal("same administrator could not resume after reauthentication")
	}
	use("2", "admin", "c")
	if initial == check("first", true) {
		t.Fatal("reused username inherited approval")
	}
	during = func() { use("1", "admin", "d") }
	check("first", false)
	during = a.Forget
	check("first", false)
	during = nil
	use("1", "admin", "e")
	status = 403
	check("first", false)
}
