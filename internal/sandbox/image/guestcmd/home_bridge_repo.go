//go:build !gueststandalone

package main

import homemanifest "github.com/inoio/agents-sandbox/internal/sandbox/image/guestcmd/homemanifest"

// The guest helper compiles in two module contexts: the repo module (here) and
// the standalone agents-sandbox-guest module built in the image stage.

type (
	mergeManifest = homemanifest.Manifest
	mergeRequest  = homemanifest.MergeRequest
	mergeResult   = homemanifest.MergeResult
)

func walkHomeManifest(root string) (mergeManifest, error) {
	return homemanifest.Walk(root)
}

func mergeHomeTree(root string, request mergeRequest) (mergeResult, error) {
	return homemanifest.Merge(root, request)
}
