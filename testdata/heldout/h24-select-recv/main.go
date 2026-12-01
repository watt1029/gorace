package main

import "sync"

var x int

func main() {
	ch1 := make(chan struct{})
	ch2 := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		x = 1
		ch1 <- struct{}{}
	}()
	go func() {
		defer wg.Done()
		select {
		case <-ch1:
		case <-ch2:
		}
		_ = x
	}()
	wg.Wait()
}
