package worker

import (
	"testing"

	"github.com/google/uuid"
)

func TestEnqueueDedupesPending(t *testing.T) {
	q := &Queue{jobs: make(chan DeployJob, 4), pending: map[uuid.UUID]struct{}{}}
	job := DeployJob{DeploymentID: uuid.New(), TeamID: uuid.New()}
	if err := q.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	if err := q.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	if len(q.jobs) != 1 {
		t.Fatalf("duplicate job enqueued: %d", len(q.jobs))
	}
	q.unpend(job.DeploymentID)
	if err := q.Enqueue(job); err != nil {
		t.Fatal(err)
	}
	if len(q.jobs) != 2 {
		t.Fatalf("job not re-enqueueable after completion: %d", len(q.jobs))
	}
}
