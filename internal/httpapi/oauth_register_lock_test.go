package httpapi

import (
	"context"
	"testing"

	"github.com/dockfin/dockfin/internal/testkit"
)

func TestLockRegistrationAfterFirstUser(t *testing.T) {
	st := testkit.OpenStore(t)
	ctx := context.Background()
	api := &API{Store: st}

	enabled, err := st.RegistrationEnabled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		if err := st.SetRegistrationEnabled(ctx, true); err != nil {
			t.Fatal(err)
		}
	}

	if api.lockRegistrationAfterFirstUser(ctx, 1) {
		t.Fatal("must not lock when users already existed")
	}
	enabled, err = st.RegistrationEnabled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !enabled {
		t.Fatal("registration should stay open when this was not the first user")
	}

	if _, _, err := st.CreateUserOAuth(ctx, "oauth-first@example.com", "OAuth First"); err != nil {
		t.Fatal(err)
	}
	if !api.lockRegistrationAfterFirstUser(ctx, 0) {
		t.Fatal("first OAuth user must lock registration")
	}
	enabled, err = st.RegistrationEnabled(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if enabled {
		t.Fatal("registration still enabled after first OAuth user")
	}
}
