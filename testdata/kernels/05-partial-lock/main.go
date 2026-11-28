package main

import "sync"

var mu sync.Mutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		n++
		mu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		n++
		done <- struct{}{}
	}()
	<-done
	<-done
}

