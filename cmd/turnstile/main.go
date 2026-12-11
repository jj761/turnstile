package main

import (
	"fmt"
	"turnstile/internal/version"
)

func main() {
	fmt.Println(version.String("turnstile"))
}
