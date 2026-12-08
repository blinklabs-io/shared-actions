package main

// #include <unistd.h>
import "C"

import "fmt"

func main() {
	C.getpid()
	fmt.Println("package-fixture 0.0.0")
}
