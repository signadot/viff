package viff

import "net/http"

// Claude on Amazon Bedrock, the bedrock provider. Bedrock serves Anthropic's Messages API as it is
// at its `bedrock-mantle` endpoint, so the call is the anthropic provider's (anthropic.go) with
// another URL, Bedrock's model ids, and a Bedrock API key sent as a bearer token in place of
// Anthropic's x-api-key. The key is the runner's like any provider's (AWS_BEARER_TOKEN_BEDROCK, the
// name AWS's tools read): what it may do is its IAM identity's, so give it Bedrock inference alone.

// DefaultBedrockBaseURL is Bedrock's Messages endpoint where none is given: us-east-1, Bedrock's
// first region, which serves the Claude models on it. Another region is its endpoint as a base
// URL (ANTHROPIC_BEDROCK_MANTLE_BASE_URL), `https://bedrock-mantle.<region>.api.aws/anthropic`.
const DefaultBedrockBaseURL = "https://bedrock-mantle.us-east-1.api.aws/anthropic"

// DefaultBedrockModel is Claude on Bedrock where a launch and the runner name no model: Bedrock's
// id for the model the anthropic provider defaults to.
const DefaultBedrockModel = "anthropic.claude-sonnet-5"

// MessagesURL is where the agent calls a provider that speaks Messages, at base (BaseURL).
func MessagesURL(base string) string { return base + "/v1/messages" }

// keyed is how the anthropic client authenticates a call: with its key.
func keyed(key string) func(*http.Request) {
	return func(req *http.Request) { req.Header.Set("x-api-key", key) }
}

// bedrockAuth is how the bedrock client authenticates a call: with a Bedrock API key as a bearer
// token and, where one is given, the Bedrock project the call runs in (headerBedrockProject). A
// project lets Bedrock account the agent's calls apart, and an IAM policy limit its key to them.
func bedrockAuth(key, project string) func(*http.Request) {
	return func(req *http.Request) {
		req.Header.Set("Authorization", "Bearer "+key)
		if project != "" {
			req.Header.Set(headerBedrockProject, project)
		}
	}
}

// headerBedrockProject names the Bedrock project a Messages call runs in, by its id: Bedrock's
// projects are Anthropic's workspaces on its Messages endpoint.
const headerBedrockProject = "anthropic-workspace-id"
