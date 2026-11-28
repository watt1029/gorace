package main

type T struct{ X int }

func main() {
	t := &T{}
	done := make(chan struct{})
	go func() {
		_ = t
		done <- struct{}{}
	}()
	go func() {
		t.X = 1
		done <- struct{}{}
	}()
	<-done
	<-done
}

