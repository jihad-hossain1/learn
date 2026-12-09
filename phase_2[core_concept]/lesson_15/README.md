# **Phase 2 — Go Core Concepts**

## **Lesson 15: File Handling in Go**

Phase 2

Lesson 15 of 18

Intermediate

File handling is an important backend skill. In real-world applications, you may need to:

- Create and manage files.
- Read and write text files.
- Store application logs.
- Import CSV and JSON files.
- Manage product images and documents.
- Process uploaded files.
- Create directories and manage file paths.

Go provides several standard library packages for this:

| Package         | Purpose                                                 |
| --------------- | ------------------------------------------------------- |
| `os`            | Create, open, read, write and delete files              |
| `io`            | Input/output operations                                 |
| `io/ioutil`     | Older file utilities (mostly replaced by `os` and `io`) |
| `bufio`         | Buffered reading and writing                            |
| `path/filepath` | File path operations                                    |
| `encoding/json` | JSON file processing                                    |

## **1. Create a file**

Go provides `os.Create()` to create a file.

```
package main

import (
    "fmt"
    "os"
)

func main() {
    file, err := os.Create("hello.txt")

    if err != nil {
        fmt.Println("Error creating file:", err)
        return
    }

    defer file.Close()

    fmt.Println("File created successfully")
}
```

**Output:**

```
File created successfully
```

This creates `hello.txt` in your current working directory.

### **Understand&#x20;**`os.Create()`

```
file, err := os.Create("hello.txt")
```

It does two things:

1. Creates a new file if it doesn't exist.
2. Truncates an existing file to zero length.

**Important:** If the file already contains data, `os.Create()` will erase that content.

### **What is&#x20;**`defer file.Close()`**?**

```
defer file.Close()
```

`defer` schedules a function call to execute when the surrounding function returns.

We'll study `defer` in detail in Lesson 18.

For now, remember to close files after using them.

## **2. Write data into a file**

You can use `WriteString()` to write text into a file.

```
package main

import (
    "fmt"
    "os"
)

func main() {
    file, err := os.Create("products.txt")

    if err != nil {
        fmt.Println(err)
        return
    }
    defer file.Close()

    _, err = file.WriteString("Laptop - 75000 BDT\n")
    if err != nil {
        fmt.Println("Write error:", err)
        return
    }

    _, err = file.WriteString("Keyboard - 2500 BDT\n")
    if err != nil {
        fmt.Println("Write error:", err)
        return
    }

    fmt.Println("Data written successfully")
}
```

**File content:**

```
Laptop - 75000 BDT
Keyboard - 2500 BDT
```

### **Understand&#x20;**`WriteString()`

```
_, err = file.WriteString("Laptop")
```

`WriteString()` returns:

- Number of bytes written.
- Error, if any.

We use `_` because we don't need the byte count in this example.

## **3. Read a file**

The simplest way to read an entire file is `os.ReadFile()`.

```
package main

import (
    "fmt"
    "os"
)

func main() {
    data, err := os.ReadFile("products.txt")

    if err != nil {
        fmt.Println("Read error:", err)
        return
    }

    fmt.Println(string(data))
}
```

**Output:**

```
Laptop - 75000 BDT
Keyboard - 2500 BDT
```

Notice:

```
data, err := os.ReadFile("products.txt")
```

The returned data is `[]byte`.

Convert it to a string using:

```
string(data)
```

### **When should you use&#x20;**`os.ReadFile()`**?**

Use it when:

- The file is relatively small.
- You need the entire file in memory.
- You are reading configuration or small JSON files.

For very large files, consider streaming instead of loading everything into memory.

## **4. Append data to an existing file**

Sometimes you want to add new data without deleting the existing content.

Use `os.OpenFile()` with `os.O_APPEND`.

```
package main

import (
    "fmt"
    "os"
)

func main() {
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

    _, err = file.WriteString("Mouse - 800 BDT\n")

    if err != nil {
        fmt.Println("Append error:", err)
        return
    }

    fmt.Println("Data appended successfully")
}
```

**Updated file:**

```
Laptop - 75000 BDT
Keyboard - 2500 BDT
Mouse - 800 BDT
```

### **Understand file flags**

| Flag          | Meaning                      |
| ------------- | ---------------------------- |
| `os.O_CREATE` | Create if file doesn't exist |
| `os.O_APPEND` | Append to the end            |
| `os.O_WRONLY` | Open for writing             |
| `os.O_RDONLY` | Open for reading             |
| `os.O_RDWR`   | Open for reading and writing |
| `os.O_TRUNC`  | Truncate existing content    |

You can combine flags using `|`.

```
os.O_APPEND | os.O_WRONLY | os.O_CREATE
```

### **What is&#x20;**`0644`**?**

This is the file permission mode used when creating a file.

On Unix-like systems:

- Owner: read and write.
- Group: read.
- Others: read.

## **5. Read a file line by line**

For large files, reading line by line is often more memory-efficient.

Go provides `bufio.Scanner`.

```
package main

import (
    "bufio"
    "fmt"
    "os"
)

func main() {
    file, err := os.Open("products.txt")

    if err != nil {
        fmt.Println(err)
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
```

**Output:**

```
Laptop - 75000 BDT
Keyboard - 2500 BDT
Mouse - 800 BDT
```

### **Understand the scanner**

```
scanner := bufio.NewScanner(file)
```

Creates a scanner for reading the file.

```
for scanner.Scan() {
    fmt.Println(scanner.Text())
}
```

Reads one line at a time.

```
scanner.Err()
```

Checks whether scanning encountered an error.

**Important:** `bufio.Scanner` has a default maximum token size of 64 KiB. If you expect larger lines, configure its buffer or use another reading approach such as `bufio.Reader`.

## **6. Create directories**

Use `os.Mkdir()` or `os.MkdirAll()`.

### **A. Create one directory**

```
err := os.Mkdir("uploads", 0755)

if err != nil {
    fmt.Println(err)
}
```

### **B. Create nested directories**

```
err := os.MkdirAll("uploads/products/images", 0755)

if err != nil {
    fmt.Println(err)
}
```

`MkdirAll()` creates missing parent directories as needed.

For example:

```
project/
├── uploads/
│   └── products/
│       └── images/
└── main.go
```

This is particularly useful for organizing uploaded files.

## **7. Check whether a file exists**

Use `os.Stat()`.

```
package main

import (
    "fmt"
    "os"
)

func main() {
    fileInfo, err := os.Stat("products.txt")

    if err != nil {
        if os.IsNotExist(err) {
            fmt.Println("File does not exist")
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
```

Useful methods:

| Method      | Purpose                   |
| ----------- | ------------------------- |
| `Name()`    | File name                 |
| `Size()`    | File size in bytes        |
| `Mode()`    | File permissions and type |
| `ModTime()` | Last modification time    |
| `IsDir()`   | Check if directory        |

## **8. Delete a file or directory**

Use `os.Remove()`.

### **Delete a file**

```
err := os.Remove("products.txt")

if err != nil {
    fmt.Println("Delete error:", err)
    return
}

fmt.Println("File deleted")
```

### **Delete an empty directory**

```
err := os.Remove("uploads")
```

### **Delete a directory and its contents**

```
err := os.RemoveAll("uploads")
```

Warning

`os.RemoveAll()` recursively deletes everything inside the specified directory. Be extremely careful with the path you pass to it.

## **9. Work with file paths**

Use `path/filepath` instead of manually joining directory names.

```
package main

import (
    "fmt"
    "path/filepath"
)

func main() {
    path := filepath.Join(
        "uploads",
        "products",
        "laptop.png",
    )

    fmt.Println("Full path:", path)
    fmt.Println("Directory:", filepath.Dir(path))
    fmt.Println("Filename:", filepath.Base(path))
    fmt.Println("Extension:", filepath.Ext(path))
}
```

Output on Linux:

```
Full path: uploads/products/laptop.png
Directory: uploads/products
Filename: laptop.png
Extension: .png
```

Other useful functions:

```
filepath.Abs("uploads/products/laptop.png")
filepath.Clean("uploads//products/../laptop.png")
filepath.IsAbs("/home/user/file.txt")
```

## **10. Working with JSON files**

Let's combine the previous lesson with file handling.

Imagine you want to save products in a local JSON file.

### **Product structure**

```
type Product struct {
    ID    int     `json:"id"`
    Name  string  `json:"name"`
    Price float64 `json:"price"`
}
```

### **Complete example**

```

package main

import (
    "encoding/json"
    "fmt"
    "os"
)

type Product struct {
    ID    int     `json:"id"`
    Name  string  `json:"name"`
    Price float64 `json:"price"`
}

func main() {
    products := []Product{
        {ID: 1, Name: "Laptop", Price: 75000},
        {ID: 2, Name: "Keyboard", Price: 2500},
        {ID: 3, Name: "Mouse", Price: 800},
    }

    // Convert Go data into JSON
    jsonData, err := json.MarshalIndent(products, "", "  ")
    if err != nil {
        fmt.Println("JSON error:", err)
        return
    }

    // Save JSON into a file
    err = os.WriteFile("products.json", jsonData, 0644)
    if err != nil {
        fmt.Println("Write error:", err)
        return
    }

    fmt.Println("Products saved successfully")

    // Read the JSON file
    fileData, err := os.ReadFile("products.json")
    if err != nil {
        fmt.Println("Read error:", err)
        return
    }

    // Convert JSON into Go data
    var loadedProducts []Product

    err = json.Unmarshal(fileData, &loadedProducts)
    if err != nil {
        fmt.Println("Decode error:", err)
        return
    }

    // Display products
    for _, product := range loadedProducts {
        fmt.Printf(
            "%d | %s | %.2f BDT\n",
            product.ID,
            product.Name,
            product.Price,
        )
    }
}

```

**Output:**

```
Products saved successfully
1 | Laptop | 75000.00 BDT
2 | Keyboard | 2500.00 BDT
3 | Mouse | 800.00 BDT
```

The generated `products.json`:

```
[
  {
    "id": 1,
    "name": "Laptop",
    "price": 75000
  },
  {
    "id": 2,
    "name": "Keyboard",
    "price": 2500
  },
  {
    "id": 3,
    "name": "Mouse",
    "price": 800
  }
]
```

### **Understand&#x20;**`os.WriteFile()`

```
os.WriteFile("products.json", jsonData, 0644)
```

It:

1. Creates the file if it doesn't exist.
2. Writes the provided bytes.
3. Truncates an existing file before writing.

This is convenient for small files. It is not a database replacement or a safe concurrent persistence mechanism.

## **11. File upload basics — Backend perspective**

Since you're learning Go for backend development, let's understand how file uploads work.

In a REST API, a frontend may send a file using `multipart/form-data`.

For example, a React frontend might submit:

```
const formData = new FormData();

formData.append("name", "Laptop");
formData.append("image", selectedFile);

await fetch("/api/products", {
    method: "POST",
    body: formData,
});
```

In Go, `net/http` provides multipart file handling.

Here is a basic HTTP upload handler:

```

package main

import (
    "fmt"
    "net/http"
    "os"
    "path/filepath"
)

func uploadHandler(w http.ResponseWriter, r *http.Request) {
    if r.Method != http.MethodPost {
        http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
        return
    }

    // Limit total request body to approximately 10 MB.
    r.Body = http.MaxBytesReader(w, r.Body, 10<<20)

    err := r.ParseMultipartForm(10 << 20)
    if err != nil {
        http.Error(w, "Invalid upload", http.StatusBadRequest)
        return
    }

    file, header, err := r.FormFile("image")
    if err != nil {
        http.Error(w, "Image is required", http.StatusBadRequest)
        return
    }
    defer file.Close()

    // Never trust the uploaded filename as a storage path.
    extension := filepath.Ext(header.Filename)

    if extension != ".jpg" && extension != ".png" {
        http.Error(w, "Only JPG and PNG allowed", http.StatusBadRequest)
        return
    }

    err = os.MkdirAll("uploads", 0755)
    if err != nil {
        http.Error(w, "Storage error", http.StatusInternalServerError)
        return
    }

    destination := filepath.Join("uploads", "product-image"+extension)

    output, err := os.Create(destination)
    if err != nil {
        http.Error(w, "Cannot save file", http.StatusInternalServerError)
        return
    }
    defer output.Close()

    _, err = io.Copy(output, file)
    if err != nil {
        http.Error(w, "Cannot write file", http.StatusInternalServerError)
        return
    }

    fmt.Fprintln(w, "File uploaded successfully")
}

func main() {
    http.HandleFunc("/upload", uploadHandler)

    fmt.Println("Server running at :8080")

    http.ListenAndServe(":8080", nil)
}

```

This example also requires importing:

```
"io"
```

**Important production considerations:**

- Check the actual file content, not just the filename extension.
- Generate unique server-side filenames.
- Set appropriate upload limits.
- Avoid overwriting existing files.
- Validate permissions and storage paths.
- Consider malware scanning when appropriate.
- Store file metadata in your database.
- Use object storage such as S3-compatible storage for larger deployments.

We'll study `net/http` in depth during Phase 5.

## **12. Important file handling functions**

Keep this reference table for future development.

| Function             | Purpose                        |
| -------------------- | ------------------------------ |
| `os.Create()`        | Create or truncate a file      |
| `os.Open()`          | Open a file for reading        |
| `os.OpenFile()`      | Open with custom flags         |
| `os.ReadFile()`      | Read entire file               |
| `os.WriteFile()`     | Write entire file              |
| `os.Mkdir()`         | Create directory               |
| `os.MkdirAll()`      | Create nested directories      |
| `os.Remove()`        | Delete file or empty directory |
| `os.RemoveAll()`     | Delete directory recursively   |
| `os.Stat()`          | Get file information           |
| `bufio.NewScanner()` | Read data incrementally        |
| `filepath.Join()`    | Join file path components      |
| `io.Copy()`          | Copy from reader to writer     |

## **13. Practice exercises**

Try these exercises in your Go project.

### **Exercise 1 — File CRUD**

Create a program that:

1. Creates `students.txt`.
2. Writes three student names.
3. Reads and displays the file.
4. Appends another student.
5. Reads the updated content.

Expected file:

```
Jihad
Rahim
Karim
Hasan
```

### **Exercise 2 — JSON file management**

Create a `products.json` file containing:

```
[
  {
    "id": 1,
    "name": "Laptop",
    "price": 75000,
    "quantity": 5
  },
  {
    "id": 2,
    "name": "Monitor",
    "price": 18500,
    "quantity": 10
  }
]
```

Your program should:

1. Read the JSON file.
2. Decode it into `[]Product`.
3. Calculate total inventory value.
4. Display all products.
5. Update the quantity of one product.
6. Save the updated JSON file.

### **Exercise 3 — Directory manager**

Create a program that creates this directory structure:

```
storage/
├── products/
├── invoices/
├── customers/
└── reports/
```

Then check whether each directory exists.

### **Exercise 4 — Bonus: CSV import**

Use Go's `encoding/csv` package to read:

```
id,name,price
1,Laptop,75000
2,Keyboard,2500
3,Mouse,800
```

Convert the records into a slice of structs and calculate the total value.

Documentation: [Go encoding/csv documentation](https://pkg.go.dev/encoding/csv?utm_source=chatgpt.com).

## **Phase 2 progress**

**Go Core Concepts**

# **5/8**

- 11\. Strings and Runes
- 12\. Packages and Modules
- 13\. Go Standard Library
- 14\. Working with JSON
- 15\. File Handling
- 16\. Interfaces and Types — Deeper Understanding
- 17\. Generics
- 18\. Defer, Panic and Recover
