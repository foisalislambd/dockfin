package paneltls

import "testing"

func TestValidPublicIPRejectsMappedAndSpecial(t *testing.T) {
	for _, s := range []string{"::ffff:8.8.8.8", "100.64.1.1", "192.168.1.1", "10.0.0.1", "192.0.2.1", "127.0.0.1", "999.1.1.1", ""} {
		if ValidPublicIP(s) {
			t.Errorf("%q must not be a valid public IP", s)
		}
	}
	if !ValidPublicIP("8.8.8.8") {
		t.Error("8.8.8.8 must be valid")
	}
}
