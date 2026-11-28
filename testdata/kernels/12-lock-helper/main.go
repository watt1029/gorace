package main

import "sync"

var mu sync.Mutex
var n int

func crit() {
	mu.Lock()
	n++
	mu.Unlock()
}

func main() {
	done := make(chan struct{})
	go func() { crit(); done <- struct{}{} }()
	go func() { crit(); done <- struct{}{} }()
	<-done
	<-done
}

