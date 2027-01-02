package coderabbit

import "testing"

func TestMaxConcurrentGHReads(t *testing.T) {
	if maxConcurrentGHReads != 4 {
		t.Fatalf("maxConcurrentGHReads = %d, want 4", maxConcurrentGHReads)
	}
}

func TestForEachConcurrentlyVisitsEachIndexOnce(t *testing.T) {
	visited := make([]int, 3)
	forEachConcurrently(len(visited), func(index int) {
		visited[index]++
	})

	for index, count := range visited {
		if count != 1 {
			t.Fatalf("index %d visited %d times, want 1", index, count)
		}
	}
}

func TestForEachConcurrentlyIgnoresEmptyWork(t *testing.T) {
	called := false
	forEachConcurrently(0, func(int) {
		called = true
	})

	if called {
		t.Fatal("visit called for zero work")
	}
}
