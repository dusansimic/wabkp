package server

import (
	"encoding/binary"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/reflect/protoregistry"

	_ "github.com/dusansimic/wabkp/backend/gen/wabkp/v1" // registers the descriptors
	"github.com/dusansimic/wabkp/backend/internal/auth"
)

// TestEveryProcedureNeedsSession walks the service descriptors of the API, so
// a new RPC is covered at once. Each procedure called without a session must
// answer "unauthenticated", except the documented public ones.
func TestEveryProcedureNeedsSession(t *testing.T) {
	h := newServer(fakePinger{}, fakePinger{})

	wantPublic := map[string]bool{
		"/wabkp.v1.AuthService/Login":        true,
		"/wabkp.v1.SystemService/GetVersion": true,
	}
	seen := map[string]bool{}
	protoregistry.GlobalFiles.RangeFilesByPackage("wabkp.v1", func(fd protoreflect.FileDescriptor) bool {
		services := fd.Services()
		for i := range services.Len() {
			svc := services.Get(i)
			methods := svc.Methods()
			for j := range methods.Len() {
				m := methods.Get(j)
				proc := "/" + string(svc.FullName()) + "/" + string(m.Name())
				seen[proc] = true
				t.Run(proc, func(t *testing.T) {
					if wantPublic[proc] {
						// The handler would need a database. The interceptor
						// check is enough: the procedure is in the public set.
						if !auth.PublicProcedures[proc] {
							t.Errorf("documented public procedure is not public in the interceptor")
						}
						return
					}
					code, body := callWithoutSession(h, proc, m.IsStreamingServer() || m.IsStreamingClient())
					unauth := code == http.StatusUnauthorized || strings.Contains(body, `"code":"unauthenticated"`)
					if !unauth {
						t.Errorf("procedure works without a session: %d %s", code, body)
					}
				})
			}
		}
		return true
	})
	if len(seen) < 10 {
		t.Fatalf("found only %d procedures: descriptors not loaded", len(seen))
	}
	for p := range wantPublic {
		if !seen[p] {
			t.Errorf("public procedure %s does not exist", p)
		}
	}
	if len(auth.PublicProcedures) != len(wantPublic) {
		t.Errorf("public set differs from the documented one: %v", auth.PublicProcedures)
	}
	for p := range auth.PublicProcedures {
		if !wantPublic[p] {
			t.Errorf("%s is public in the interceptor but not documented as public here", p)
		}
	}
}

func callWithoutSession(h http.Handler, proc string, streaming bool) (int, string) {
	var req *http.Request
	if streaming {
		// Connect streaming envelope: flag byte, 4 byte length, JSON message.
		msg := []byte("{}")
		env := append([]byte{0, 0, 0, 0, 0}, msg...)
		binary.BigEndian.PutUint32(env[1:5], uint32(len(msg)))
		req = httptest.NewRequest(http.MethodPost, proc, strings.NewReader(string(env)))
		req.Header.Set("Content-Type", "application/connect+json")
	} else {
		req = httptest.NewRequest(http.MethodPost, proc, strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Connect-Protocol-Version", "1")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}
