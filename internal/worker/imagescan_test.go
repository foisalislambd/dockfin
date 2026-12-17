package worker

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
)

func TestAdvisoryScanRefsDedupesAndDropsInvalid(t *testing.T) {
	got := advisoryScanRefs([]string{"nginx:alpine", "nginx:alpine", "bad ref; rm -rf /", "", "postgres:16-alpine"})
	want := []string{"nginx:alpine", "postgres:16-alpine"}
	if len(got) != len(want) {
		t.Fatalf("got %v want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v want %v", got, want)
		}
	}
}

func TestAdvisoryScanPayloadCarriesDeployment(t *testing.T) {
	serverID, deploymentID, resourceID := uuid.New(), uuid.New(), uuid.New()
	var p map[string]string
	if err := json.Unmarshal(advisoryScanPayload(serverID, deploymentID, resourceID, "application", "nginx:alpine"), &p); err != nil {
		t.Fatal(err)
	}
	if p["server_id"] != serverID.String() || p["deployment_id"] != deploymentID.String() ||
		p["resource_id"] != resourceID.String() || p["resource_type"] != "application" ||
		p["image"] != "nginx:alpine" {
		t.Fatalf("payload = %v", p)
	}
}
