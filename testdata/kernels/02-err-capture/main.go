package main

import "fmt"

func main() {
	var err error
	done := make(chan struct{})
	go func() {
		err = fmt.Errorf("a")
		done <- struct{}{}
	}()
	go func() {
		err = fmt.Errorf("b")
		done <- struct{}{}
	}()
	<-done
	<-done
	_ = err
}

