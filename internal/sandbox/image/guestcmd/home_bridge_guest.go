//go:build gueststandalone

package main

import homemanifest "agents-sandbox-guest/homemanifest"

// The guest helper compiles in two module contexts: the repo module and the
// standalone agents-sandbox-guest module built in the image stage (here).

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
