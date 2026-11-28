package main

var cfg = map[string]int{"a": 1, "b": 2}

func main() {
	done := make(chan struct{})
	go func() {
		_ = cfg["a"]
		done <- struct{}{}
	}()
	<-done
}

