package student

import "errors"

func CreateStudent(name string, age int8)(Student, error){
	
	if name == "" {
		return Student{},errors.New("name can't to empty")
	}

	if age <= 0 {
		return  Student{},errors.New("age can't be zero")
	}

	return Student{
		ID: 1,
		Name: name,
		Age: age,
	},nil
}