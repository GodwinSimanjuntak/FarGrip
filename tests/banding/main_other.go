//go:build !windows

package main

import "fmt"

func main() {
	fmt.Println("Alat ini membaca layar Windows, jadi hanya jalan di PC pengontrol yang memakai Windows.")
}
