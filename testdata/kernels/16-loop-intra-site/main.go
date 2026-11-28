package main

import "sync"

func main() {
	s := make([]int, 10)
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			s[0]++
			wg.Done()
		}()
	}
	wg.Wait()
}

