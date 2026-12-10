package action

import (
	"strings"
	"testing"

	"go.viff.dev/viff/pkg/launch"
	"go.viff.dev/viff/pkg/runner"
)

// A charter whose spawn writes the retired Portkey virtual key into its agent's annotations is
// refused where it is installed, with its author present, not at a firing.
func TestASpawnWritingTheVirtualKeyIsRefusedAtInstall(t *testing.T) {
	a := Action{Spawn: &launch.Spec{Prompt: "go", Agent: &runner.Agent{Name: "viff",
		Annotations: map[string]string{launch.AnnotationVirtualKey: "vk"}}}}
	if err := a.Validate(); err == nil || !strings.Contains(err.Error(), launch.AnnotationVirtualKey) {
		t.Errorf("validated: %v", err)
	}
}
