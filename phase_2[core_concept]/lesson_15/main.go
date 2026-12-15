package main

import (
	"bufio"
	"fmt"
	"os"
)

func fileCreate() {
	file, err := os.Create("hello.txt")
	if err != nil {
		fmt.Println("Error crt file:", err)
		return
	}

	defer file.Close()

	fmt.Println("file crt scs!")
}

func writeFile() {
	file, err := os.Create("products.txt")

	if err != nil {
		fmt.Println(err)
		return
	}
	defer file.Close()

	_, err = file.WriteString("Laptop - 750000 BDT\n")
	if err != nil {
		fmt.Println("Write error:", err)
		return
	}

	_, err = file.WriteString("Keyboard - 2500 BDT\n")
	if err != nil {
		fmt.Println("Write error:", err)
		return
	}

	fmt.Println("Data written success")
}

func readFile() {
	data, err := os.ReadFile("products.txt")
	if err != nil {
		fmt.Println("Read error:", err)
		return
	}

	fmt.Println(string(data))
}

func openFile() {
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
		fmt.Println("Append error:", err)
		return
	}

	fmt.Println("Data appended scs")
}

func bufferFileRead() {
	file, err := os.Open("products.txt")

	if err != nil {
		fmt.Println("err:", err)
		return
	}
	defer file.Close()

	scanner := bufio.NewScanner(file)

	for scanner.Scan() {
		line := scanner.Text()
		fmt.Println(line)
	}

	if err := scanner.Err(); err != nil {
		fmt.Println("Scanning error:", err)
	}

}

func directory() {
	err := os.Mkdir("upl", 0755)

	if err != nil {
		fmt.Println("directory create error:", err)
	}

	fmt.Println("directory created done.")

	// nested directory
	errMultiple := os.MkdirAll("uploads/products/files", 0755)
	if errMultiple != nil {
		fmt.Println(errMultiple)
	}

	fmt.Println("multiple directory created done.")
}

func fileInfo() {
	fileInfo, err := os.Stat("products.txt")

	if err != nil {
		if os.IsNotExist(err) {
			fmt.Println("File does not exist.")
			return
		}

		fmt.Println("Error:", err)
		return
	}

	fmt.Println("File exists")
	fmt.Println("File name:", fileInfo.Name())
	fmt.Println("File size:", fileInfo.Size())
	fmt.Println("Is directory:", fileInfo.IsDir())
}

func removeFile() {
	err := os.Remove("products.txt")

	if err != nil {
		fmt.Println("Delete error:", err)
		return
	}

	fmt.Println("File deleted")
}

func emptyDirRmv() {
	err := os.Remove("upl")
	if err != nil {
		fmt.Println("Delete Error:", err)
		return
	}

	fmt.Println("Directory delete")
}

func contentWithDirRemove() {
	err := os.RemoveAll("uploads")
	if err != nil {
		fmt.Println("Delete errDirWithCtn:", err)
		return
	}

	fmt.Println("DirWithCtn delete")
}

func removeDirectory() {
	// emptyDirRmv()
	contentWithDirRemove()
}

func osPKG() {
	// fileCreate()
	// writeFile()
	// readFile()
	// openFile()
	// bufferFileRead()
	// directory()
	// fileInfo()
	// removeFile()
	removeDirectory()
}

func main() {
	fmt.Println("<Lesson 15>")
	osPKG()
}
