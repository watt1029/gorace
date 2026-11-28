package main

import "sync"

var mu1, mu2 sync.Mutex
var n int

func main() {
	done := make(chan struct{})
	go func() {
		mu1.Lock()
		n++
		mu1.Unlock()
		done <- struct{}{}
	}()
	go func() {
		mu2.Lock()
		n++
		mu2.Unlock()
		done <- struct{}{}
	}()
	<-done
	<-done
}

