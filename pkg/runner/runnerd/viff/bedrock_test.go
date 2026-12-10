package viff

import (
	"context"
	"testing"
)

// Bedrock's endpoint is its Messages API in us-east-1, and a base URL given is where it is called
// instead.
func TestBedrockIsCalledAtItsEndpoint(t *testing.T) {
	if got := BaseURL(ProviderBedrock, Endpoint{}); got != "https://bedrock-mantle.us-east-1.api.aws/anthropic" {
		t.Errorf("bedrock is called at %s", got)
	}
	if got, _ := ModelHost(ProviderBedrock, Endpoint{}); got != "bedrock-mantle.us-east-1.api.aws" {
		t.Errorf("bedrock's host is %s", got)
	}
	if got := BaseURL(ProviderBedrock, Endpoint{BaseURL: "https://bedrock-mantle.us-west-2.api.aws/anthropic/"}); got != "https://bedrock-mantle.us-west-2.api.aws/anthropic" {
		t.Errorf("bedrock at a base url given is called at %s", got)
	}
}

// A CALL TO BEDROCK IS THE ANTHROPIC PROVIDER'S MESSAGES CALL, with Bedrock's model id and its API
// key as a bearer token, and no x-api-key.
func TestBedrockIsMessagesWithABearerKey(t *testing.T) {
	e := &endpoint{status: 200, answers: []string{`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`}}
	c, err := clientFor(ProviderBedrock, Endpoint{APIKey: "bk", BaseURL: serveEndpoint(t, e)}, "")
	if err != nil {
		t.Fatal(err)
	}
	msg, finish, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil)
	if err != nil || finish != "stop" || msg.Content != "done" {
		t.Fatalf("got %+v %q %v", msg, finish, err)
	}
	req := e.got[0]
	if req.URL.Path != "/v1/messages" || req.Header.Get("Authorization") != "Bearer bk" || req.Header.Get("x-api-key") != "" {
		t.Errorf("called at %s with Authorization %q, x-api-key %q", req.URL.Path, req.Header.Get("Authorization"), req.Header.Get("x-api-key"))
	}
	if req.Header.Get("anthropic-version") == "" {
		t.Error("no anthropic-version")
	}
	if got := e.field(t, 0, "model"); got != `"`+DefaultBedrockModel+`"` {
		t.Errorf("the model is %s", got)
	}
	if _, err := clientFor(ProviderBedrock, Endpoint{}, ""); err == nil {
		t.Error("bedrock with no key: built")
	}
}

// A BEDROCK CALL RUNS IN THE PROJECT ITS ENDPOINT NAMES, by its id in anthropic-workspace-id, and
// with none named it names none: Bedrock runs it in the region's default project.
func TestABedrockCallNamesItsProject(t *testing.T) {
	for _, project := range []string{"proj_abc123", ""} {
		e := &endpoint{status: 200, answers: []string{`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`}}
		c, err := clientFor(ProviderBedrock, Endpoint{APIKey: "bk", BaseURL: serveEndpoint(t, e), Project: project}, "")
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil); err != nil {
			t.Fatal(err)
		}
		req := e.got[0]
		if got := req.Header.Get("anthropic-workspace-id"); got != project {
			t.Errorf("project %q: the call names %q", project, got)
		}
		if _, named := req.Header["Anthropic-Workspace-Id"]; project == "" && named {
			t.Error("no project: the call names one, empty")
		}
		if req.Header.Get("Authorization") != "Bearer bk" {
			t.Errorf("project %q: Authorization %q", project, req.Header.Get("Authorization"))
		}
	}
}

// The anthropic provider names no project, whatever its endpoint holds: projects are Bedrock's.
func TestAnthropicNamesNoProject(t *testing.T) {
	e := &endpoint{status: 200, answers: []string{`{"content":[{"type":"text","text":"done"}],"stop_reason":"end_turn"}`}}
	c, err := clientFor(ProviderAnthropic, Endpoint{APIKey: "ak", BaseURL: serveEndpoint(t, e), Project: "proj_abc123"}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.complete(context.Background(), []chatMessage{{Role: "user", Content: "go"}}, nil); err != nil {
		t.Fatal(err)
	}
	if got := e.got[0].Header.Get("anthropic-workspace-id"); got != "" {
		t.Errorf("anthropic names project %q", got)
	}
}
