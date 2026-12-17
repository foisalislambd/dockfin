package worker

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/dockfin/dockfin/internal/imagescan"
	"github.com/dockfin/dockfin/internal/sshdial"
	"github.com/dockfin/dockfin/internal/store"
	"github.com/google/uuid"
)

func (q *Queue) scanDeployedImages(ctx context.Context, teamID, serverID, deploymentID, resourceID uuid.UUID, kind string, refs []string, log func(stage, line string)) error {
	policy, err := q.Store.ImageScanPolicy(ctx)
	if err != nil {
		// Fail closed: if the policy cannot be loaded we cannot know
		// whether the gate is set to block.
		return fmt.Errorf("image scan policy: %w", err)
	}
	if !policy.Enabled || len(refs) == 0 {
		return nil
	}
	if policy.Gate != "block" {
		// Advisory scan (gate off/warn): the container is already up, so
		// holding the deployment in_progress while Syft/Grype pull and run
		// makes a live app read as a stuck deploy. Queue the scan as a
		// background job and let the deployment finish now. Only the
		// blocking gate scans synchronously, before "finished".
		return q.enqueueAdvisoryScans(ctx, teamID, serverID, deploymentID, resourceID, kind, refs, log)
	}
	client, err := sshdial.DialClient(ctx, q.Store, q.SSH, teamID, serverID)
	if err != nil {
		if policy.Gate == "block" {
			return fmt.Errorf("image scan: %w", err)
		}
		if log != nil {
			log("scan", "image scan skipped: "+err.Error())
		}
		return nil
	}
	ignored, err := q.Store.ImageScanIgnores(ctx, teamID)
	if err != nil {
		return err
	}
	var blocked string
	seen := map[string]struct{}{}
	for _, ref := range refs {
		if _, dup := seen[ref]; dup {
			continue
		}
		seen[ref] = struct{}{}
		if !imagescan.ValidImageRef(ref) {
			if policy.Gate == "block" {
				blocked = fmt.Sprintf("invalid image reference %q", ref)
			}
			continue
		}
		if log != nil {
			log("scan", "Scanning "+ref)
		}
		raw, runErr := imagescan.Run(client, ref)
		scan := store.ImageScan{
			TeamID: teamID, ResourceType: kind, ResourceID: resourceID, DeploymentID: &deploymentID,
			ServerID: &serverID, ImageRef: ref, Status: "completed", Findings: []byte("[]"),
		}
		if runErr != nil {
			scan.Status = "failed"
			scan.Error = runErr.Error()
			if policy.Gate == "block" {
				blocked = runErr.Error()
			} else if log != nil {
				log("scan", "image scan failed: "+runErr.Error())
			}
		} else {
			sum, perr := imagescan.ParseGrype(raw, ignored)
			if perr != nil {
				scan.Status = "failed"
				scan.Error = perr.Error()
				if policy.Gate == "block" {
					blocked = perr.Error()
				} else if log != nil {
					log("scan", "image scan parse failed: "+perr.Error())
				}
			} else {
				scan.Critical, scan.High, scan.Medium, scan.Low, scan.Unknown = sum.Critical, sum.High, sum.Medium, sum.Low, sum.Unknown
				b, _ := json.Marshal(sum.Findings)
				scan.Findings = b
				if log != nil {
					log("scan", fmt.Sprintf("%s: %d critical, %d high, %d medium, %d low", ref, sum.Critical, sum.High, sum.Medium, sum.Low))
				}
				if policy.Gate == "block" && sum.Critical > 0 {
					blocked = fmt.Sprintf("%s has %d critical vulnerabilities", ref, sum.Critical)
				}
			}
		}
		if _, err := q.Store.InsertImageScan(ctx, scan); err != nil && log != nil {
			log("scan", "record image scan failed: "+err.Error())
		}
	}
	if blocked != "" {
		return fmt.Errorf("image scan blocked the deploy: %s", blocked)
	}
	return nil
}

// advisoryScanRefs dedupes refs and drops invalid ones (advisory mode
// never blocks a deploy on a bad ref).
func advisoryScanRefs(refs []string) []string {
	seen := map[string]struct{}{}
	var out []string
	for _, ref := range refs {
		if _, dup := seen[ref]; dup {
			continue
		}
		seen[ref] = struct{}{}
		if !imagescan.ValidImageRef(ref) {
			continue
		}
		out = append(out, ref)
	}
	return out
}

func advisoryScanPayload(serverID, deploymentID, resourceID uuid.UUID, kind, ref string) []byte {
	payload, _ := json.Marshal(map[string]string{
		"server_id":     serverID.String(),
		"resource_type": kind,
		"resource_id":   resourceID.String(),
		"deployment_id": deploymentID.String(),
		"image":         ref,
	})
	return payload
}

func (q *Queue) enqueueAdvisoryScans(ctx context.Context, teamID, serverID, deploymentID, resourceID uuid.UUID, kind string, refs []string, log func(stage, line string)) error {
	queued := 0
	for _, ref := range advisoryScanRefs(refs) {
		if _, err := q.Store.EnqueueJob(ctx, teamID, "image_scan", advisoryScanPayload(serverID, deploymentID, resourceID, kind, ref)); err != nil {
			if log != nil {
				log("finalize", "Warning: could not queue image scan for "+ref+": "+err.Error())
			}
			continue
		}
		queued++
	}
	if queued > 0 && log != nil {
		log("finalize", "Image scan queued — it runs in the background; results appear under Vulnerabilities")
	}
	return nil
}
