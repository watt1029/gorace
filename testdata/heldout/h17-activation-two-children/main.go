package main

import "sync"

func job() {
	var n int
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		n++
	}()
	go func() {
		defer wg.Done()
		_ = n
	}()
	wg.Wait()
}

func main() {
	for i := 0; i < 2; i++ {
		job()
	}
}
