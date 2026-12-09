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
