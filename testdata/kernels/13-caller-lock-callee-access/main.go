package main

import "sync"

var mu sync.Mutex
var n int

func write() { n++ }

func main() {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		write()
		mu.Unlock()
		done <- struct{}{}
	}()
	go func() {
		mu.Lock()
		write()
		mu.Unlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}

