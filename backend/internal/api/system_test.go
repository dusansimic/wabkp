package api

import (
	"context"
	"testing"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
)

func TestGetVersion(t *testing.T) {
	res, err := SystemService{}.GetVersion(context.Background(), &wabkpv1.GetVersionRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if res.GetVersion() == "" || res.GetGoVersion() == "" {
		t.Errorf("empty fields: %v", res)
	}
}
