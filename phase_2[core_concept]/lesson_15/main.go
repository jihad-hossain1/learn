package main

import (
	"fmt"
	"os"
)

func fileCreate(){
	file,err := os.Create("hello.txt")
	if err != nil {
		fmt.Println("Error crt file:",err)
		return
	}

	defer file.Close()

	fmt.Println("file crt scs!")
}

func writeFile(){
	file, err := os.Create("products.txt")

	if err != nil {
		fmt.Println(err)
		return
	}
	defer file.Close()

	_,err = file.WriteString("Laptop - 750000 BDT\n")
	if err != nil {
		fmt.Println("Write error:", err)
		return
	}

	_, err = file.WriteString("Keyboard - 2500 BDT\n")
	if err != nil {
		fmt.Println("Write error:",err)
		return
	}

	fmt.Println("Data written success")
}

func readFile(){
	data, err := os.ReadFile("products.txt")
	if err != nil {
		fmt.Println("Read error:",err)
		return
	}

	fmt.Println(string(data))
}

func openFile(){
	file, err := os.OpenFile(
		"products.txt",
		os.O_APPEND|os.O_WRONLY|os.O_CREATE,
		0644,
	)

	if err != nil {
		fmt.Println(err)
		return
	}
	defer file.Close()

	_, err = file.WriteString("Mouse 3 - 900 BDT\n")

	if err != nil {
		fmt.Println("Append error:",err)
		return
	}

	fmt.Println("Data appended scs")
}

func osPKG(){
	// fileCreate()
	// writeFile()
	// readFile()
	openFile()
}

func main() {
	fmt.Println("<Lesson 15>")
	osPKG()
}