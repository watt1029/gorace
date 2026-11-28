package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		counter = 1
		done <- struct{}{}
	}()
	go func() {
		_ = counter
		done <- struct{}{}
	}()
	<-done
	<-done
}

