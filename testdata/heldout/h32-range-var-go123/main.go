package main

import "sync"

func main() {
	items := []int{1, 2, 3, 4}
	results := make([]int, len(items))
	var wg sync.WaitGroup
	for i, v := range items {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = v * 2
		}()
	}
	wg.Wait()
	_ = results
}
