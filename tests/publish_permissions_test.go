package workflows

import (
	"os"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestBinaryPublishingUsesOnlyRequiredTokenPermissions(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/reuseable-publish.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Permissions map[string]string
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"contents": "write", "id-token": "write", "attestations": "write"}
	if got := workflow.Jobs["build-binaries"].Permissions; !reflect.DeepEqual(got, want) {
		t.Fatalf("binary uploads and attestations require %v, got %v", want, got)
	}
}

func TestImageAttestationsPushWithoutStorageRecords(t *testing.T) {
	// Count each build's registry attestations so removing a step cannot satisfy the check.
	for file, want := range map[string]map[string]int{
		"reuseable-publish-docker-multiarch.yml": {"build-amd64": 2, "build-arm64": 2},
		"reuseable-publish.yml":                  {"build-image-amd64": 4, "build-image-arm64": 4},
		"reuseable-publish-desktop.yml":          {"build-images": 2},
	} {
		t.Run(file, func(t *testing.T) {
			wf := readReusableWorkflow(t, "../.github/workflows/"+file)
			got := make(map[string]int)
			for id, job := range wf.Jobs {
				for _, step := range job.Steps {
					action, _, _ := strings.Cut(step.Uses, "@")
					if action != "actions/attest" && action != "actions/attest-build-provenance" {
						continue
					}
					if step.With["subject-path"] != "" {
						continue
					}
					got[id]++
					if step.With["push-to-registry"] != "true" || step.With["create-storage-record"] != "false" {
						t.Errorf("%s/%s must push provenance with create-storage-record explicitly false", id, step.Name)
					}
				}
			}
			if !reflect.DeepEqual(got, want) {
				t.Errorf("image attestation counts = %v, want %v", got, want)
			}
		})
	}
}
