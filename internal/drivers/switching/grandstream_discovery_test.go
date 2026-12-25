package switching

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestOpenDispatchesGrandstreamWhenOtherProbesReturn400(t *testing.T) {
	const (
		user  = "admin"
		pass  = "fixture-pass"
		nonce = "987654321"
		token = "gwn-dispatch-token"
	)
	loggedOut := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		write := func(data any) {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{"code": 200, "msg": "success", "data": data})
		}
		if r.URL.Path == "/get.cgi" {
			switch r.URL.Query().Get("cmd") {
			case "get_product_name":
				write(map[string]string{"productName": "GWN7721P"})
				return
			case "get_nonce":
				write(map[string]string{"nonce": nonce})
				return
			case "get_sysinfo":
				if r.Header.Get("Authorization") != token {
					http.Error(w, "unauth", http.StatusUnauthorized)
					return
				}
				write(map[string]any{
					"devName": "GWN7721P", "macAddr": "02:00:00:77:21:99",
					"hwVer": "V1.1A", "sysVer": "1.0.7.128", "bootVer": "1.0.23",
					"sysObjID": "1.3.6.1.4.1.42397", "upTime": 42,
				})
				return
			case "get_port_basic":
				list := make([]map[string]int, 10)
				for i := range 10 {
					pt := 1
					if i >= 8 {
						pt = 3
					}
					list[i] = map[string]int{"pid": i + 1, "type": pt}
				}
				write(map[string]any{"list": list})
				return
			}
		}
		if r.URL.Path == "/set.cgi" {
			switch r.URL.Query().Get("cmd") {
			case "login":
				var body struct{ Username, Password string }
				_ = json.NewDecoder(r.Body).Decode(&body)
				want := sha256.Sum256([]byte(user + ":" + nonce + ":" + pass))
				if body.Username != user || body.Password != hex.EncodeToString(want[:]) {
					http.Error(w, "bad creds", http.StatusForbidden)
					return
				}
				write(map[string]any{"token": token, "errorCode": 0})
				return
			case "logout":
				loggedOut = true
				write(nil)
				return
			}
		}
		// Match real Grandstream GWN7721P HTTP server behavior: unfamiliar probe
		// paths (including /iss/specific/web_pub_key_data.js) return HTTP 400.
		http.Error(w, "bad request", http.StatusBadRequest)
	}))
	defer srv.Close()

	conn, err := Open(t.Context(), srv.URL, Options{AllowHTTP: true}, func(bool) (string, string, error) {
		return user, pass, nil
	})
	if err != nil {
		t.Fatalf("Open Grandstream fixture: %v", err)
	}
	id := conn.Identity()
	if conn.Family != "Grandstream GWN772x" || id.Brand != "Grandstream" || id.Model != "GWN7721P" || id.Hardware != "V1.1A" || id.Firmware != "1.0.7.128" {
		t.Fatalf("unexpected connection family=%q id=%+v", conn.Family, id)
	}
	conn.Close()
	if !loggedOut {
		t.Fatal("Close() did not log out of the Grandstream session")
	}
}
