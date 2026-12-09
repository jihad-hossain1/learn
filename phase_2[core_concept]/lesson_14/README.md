# **Phase 2 — Go Core Concepts**

## **Lesson 14: Working with JSON in Go (**`encoding/json`**)**

Phase 2

Lesson 14 of 18

Intermediate Beginner

JSON is one of the most important concepts for backend development.

When building REST APIs, you'll frequently need to:

- Convert Go structs into JSON responses.
- Receive JSON data from frontend applications.
- Parse JSON request bodies.
- Validate incoming data.
- Handle nested JSON objects and arrays.
- Work with optional JSON fields.

In Node.js, you use `JSON.stringify()` and `JSON.parse()`. In Go, the standard library provides the `encoding/json` package.

## **1. What is JSON?**

JSON stands for JavaScript Object Notation.

Example:

```
{
  "id": 101,
  "name": "Laptop",
  "price": 75000.50,
  "inStock": true
}
```

JSON supports these data types:

| JSON type | Go type                         |
| --------- | ------------------------------- |
| String    | `string`                        |
| Number    | `int`, `float64`, etc.          |
| Boolean   | `bool`                          |
| Object    | `struct`, `map`                 |
| Array     | `slice`, array                  |
| Null      | `nil` (for compatible Go types) |

## **2. Import the&#x20;**`encoding/json`**&#x20;package**

```
package main

import (
    "encoding/json"
    "fmt"
)
```

The two most important functions are:

| Function           | Purpose               |
| ------------------ | --------------------- |
| `json.Marshal()`   | Go value → JSON bytes |
| `json.Unmarshal()` | JSON bytes → Go value |

Think of it like this:

**Go Struct**

Product
