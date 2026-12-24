package cognito

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestProbe(t *testing.T) {
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/.well-known/openid-configuration") {
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer ok.Close()
	if err := probe(context.Background(), ok.URL+"/us-east-1_pool/.well-known/openid-configuration", ok.Client()); err != nil {
		t.Errorf("pool alcanzable: %v", err)
	}
	if err := probe(context.Background(), ok.URL+"/otra-ruta", ok.Client()); err == nil || strings.Contains(err.Error(), ok.URL) {
		t.Errorf("404: esperaba error saneado, obtuvo %v", err)
	}
	ok.Close()
	if err := probe(context.Background(), ok.URL+"/x", ok.Client()); err == nil || err.Error() != "idp:cognito no alcanzable" {
		t.Errorf("caído: esperaba 'idp:cognito no alcanzable', obtuvo %v", err)
	}
}
