package main

import "sync"

var mu sync.RWMutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.RLock()
		_ = n
		mu.RUnlock()
		done <- struct{}{}
	}()
	go func() {
		mu.RLock()
		_ = n
		mu.RUnlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}

