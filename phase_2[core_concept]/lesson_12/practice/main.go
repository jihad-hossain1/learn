package main

import (
	"fmt"

	"example.com/student-app/student"
)

func main(){
	fmt.Println("Student App")
	
	st1, _ := student.CreateStudent("Ariful",20)
	st2, _ := student.CreateStudent("Rofiqul",23)

	fmt.Println(st1)
	fmt.Println(st2)

}