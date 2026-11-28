package main

var counter int

func main() {
	done := make(chan struct{})
	go func() {
		for i := 0; i < 1000; i++ {
			counter++
		}
		done <- struct{}{}
	}()
	go func() {
		for i := 0; i < 1000; i++ {
			counter++
		}
		done <- struct{}{}
	}()
	<-done
	<-done
}

