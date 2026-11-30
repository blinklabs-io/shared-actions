package workflows

import (
	"encoding/json"
	"os"
	"os/exec"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestCommonGoCIConfigBehavior(t *testing.T) {
	cmd := exec.CommandContext(t.Context(), "python3", "go_ci_config_test.py")
	cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("Go CI configuration: %v\n%s", err, output)
	}
}

func TestCommonGoCIStagesAndSettingsContract(t *testing.T) {
	data, err := os.ReadFile("../.github/workflows/reuseable-go-ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Uses  string
			Needs string
			With  map[string]any
		}
	}
	if err := yaml.Unmarshal(data, &workflow); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"tests", "checks", "nilaway", "race"} {
		job := workflow.Jobs[name]
		if job.Needs != "prepare" || job.Uses != "./.github/workflows/reuseable-go-test.yml" {
			t.Errorf("%s must independently call the implementation from the same commit", name)
		}
	}
	if workflow.Jobs["checks"].With["run-nilaway"] != false || workflow.Jobs["nilaway"].With["run-golangci-lint"] != false {
		t.Error("lint and NilAway must run independently")
	}
	data, err = os.ReadFile("../go-ci/settings.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]struct {
		Type string `json:"type"`
	}
	if err := json.Unmarshal(data, &schema); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile("../.github/workflows/reuseable-go-test.yml")
	if err != nil {
		t.Fatal(err)
	}
	var core struct {
		On struct {
			Call struct {
				Inputs map[string]struct {
					Type    string
					Default any
				}
			} `yaml:"workflow_call"`
		} `yaml:"on"`
		Jobs map[string]struct{ Steps []struct{ Name, If string } }
	}
	if err := yaml.Unmarshal(data, &core); err != nil {
		t.Fatal(err)
	}
	for key, item := range schema {
		if key == "analysis-go-version" || key == "analysis-platform" || key == "race-go-version" || key == "race-platform" {
			continue
		}
		if v, ok := core.On.Call.Inputs[key]; !ok || v.Type != item.Type {
			t.Errorf("common setting %s does not match the implementation input", key)
		}
		for _, name := range []string{"tests", "checks", "nilaway", "race"} {
			if _, ok := workflow.Jobs[name].With[key]; !ok {
				t.Errorf("%s omits common setting %s", name, key)
			}
		}
	}
	if core.On.Call.Inputs["run-tests"].Default != true || core.On.Call.Inputs["prepare-before-build"].Default != false {
		t.Error("legacy callers must retain their normal tests and preparation order")
	}
	for _, step := range core.Jobs["go-test"].Steps {
		if step.Name == "go-test" && step.If != "inputs.run-tests" {
			t.Error("analysis stage would execute normal tests")
		}
	}
}
