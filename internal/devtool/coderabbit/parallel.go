package coderabbit

import "sync"

// maxConcurrentGHReads bounds how many independent gh reads run at once. A small
// limit hides gh's per-call latency without tripping GitHub's secondary limits.
const maxConcurrentGHReads = 4

// forEachConcurrently invokes visit for every index in [0, count) with at most
// maxConcurrentGHReads calls in flight, and waits for all of them to finish.
func forEachConcurrently(count int, visit func(int)) {
	if count <= 0 {
		return
	}
	workers := min(maxConcurrentGHReads, count)
	indices := make(chan int)
	var wait sync.WaitGroup
	wait.Add(workers)
	for range workers {
		go func() {
			defer wait.Done()
			for index := range indices {
				visit(index)
			}
		}()
	}
	for index := range count {
		indices <- index
	}
	close(indices)
	wait.Wait()
}
