package main

var data int

func main() {
	ch := make(chan struct{})
	go func() {
		data = 42
		ch <- struct{}{}
	}()
	<-ch
	println(data)
}

