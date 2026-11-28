package main

func main() {
	done := make(chan struct{})
	go func() {
		sum := 0
		for i := 0; i < 1000; i++ {
			sum++
		}
		_ = sum
		done <- struct{}{}
	}()
	go func() {
		sum := 0
		for i := 0; i < 1000; i++ {
			sum++
		}
		_ = sum
		done <- struct{}{}
	}()
	<-done
	<-done
}

