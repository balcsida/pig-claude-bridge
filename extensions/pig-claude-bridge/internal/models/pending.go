package models

import "encoding/json"

// pendingJSON holds models Claude Code ships before pi-ai's catalog does, in
// pi-ai's entry shape. Drop an entry once a regenerated catalog carries its id;
// TestPendingEntriesLeaveWithTheCatalog fails until that happens.
//
// claude-mythos-5-2 and claude-mythos-5-1: Claude Code 2.1.328's catalog, the
// Fable entries of the same version under the Mythos id (5.1 defaults to 64K
// output). Both answered a live probe; claude-mythos-5 was refused, so it is
// not listed.
const pendingJSON = `[
{"api":"anthropic-messages","baseUrl":"https://api.anthropic.com","compat":{"forceAdaptiveThinking":true,"supportsMidConvoEffort":true,"supportsMidConvoSystemMessages":true,"supportsMidConvoToolChanges":true,"supportsStrictTools":true},"contextWindow":1000000,"cost":{"cacheRead":0.2,"cacheWrite":10,"input":8,"output":40},"id":"claude-mythos-5-2","input":["text","image"],"inputLimits":{"images":{"maxPerRequest":600,"resize":{"jpegQuality":80,"maxBytes":4718592,"maxHeight":2000,"maxWidth":2000}},"maxRequestBytes":33554432},"maxTokens":128000,"name":"Claude Mythos 5.2","promptCache":{"long":3600,"short":300},"provider":"anthropic","reasoning":true,"thinkingLevelMap":{"max":"max","off":null,"xhigh":"xhigh"},"type":"chat"},
{"api":"anthropic-messages","baseUrl":"https://api.anthropic.com","compat":{"forceAdaptiveThinking":true,"supportsMidConvoEffort":true,"supportsMidConvoSystemMessages":true,"supportsMidConvoToolChanges":true,"supportsStrictTools":true},"contextWindow":1000000,"cost":{"cacheRead":0.25,"cacheWrite":12.5,"input":10,"output":50},"id":"claude-mythos-5-1","input":["text","image"],"inputLimits":{"images":{"maxPerRequest":600,"resize":{"jpegQuality":80,"maxBytes":4718592,"maxHeight":2000,"maxWidth":2000}},"maxRequestBytes":33554432},"maxTokens":64000,"name":"Claude Mythos 5.1","promptCache":{"long":3600,"short":300},"provider":"anthropic","reasoning":true,"thinkingLevelMap":{"max":"max","off":null,"xhigh":"xhigh"},"type":"chat"}
]`

func pendingEntries() []map[string]any {
	var entries []map[string]any
	if err := json.Unmarshal([]byte(pendingJSON), &entries); err != nil {
		panic("models: pending catalog is invalid: " + err.Error())
	}
	return entries
}
