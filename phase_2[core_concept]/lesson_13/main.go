package main

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func formatString() {
	price := 100.45

	msg := fmt.Sprintf("Product price: %.2f BDT", price)

	fmt.Println(msg)
}

func stringsPKG() {
	name := "  Go programming language   "

	fmt.Println(strings.TrimSpace(name))
	fmt.Println(strings.ToUpper(name))
	fmt.Println(strings.ToLower(name))
	fmt.Println(strings.Contains(name, "go"))
	fmt.Println(strings.HasPrefix(name, " Go"))
	fmt.Println(strings.ReplaceAll(name, "Go", "Golang"))
}

func strconvPKG() {
	// string to integer
	qty, err := strconv.Atoi("25")
	if err != nil {
		fmt.Println("Invalid qty:", err)
		return
	}

	fmt.Println(qty + 5)

	// string to float
	price, err := strconv.ParseFloat("123.57", 64)
	if err != nil {
		fmt.Println("invalid price:", err)
		return
	}

	fmt.Println(price)

	// integer to string
	id := strconv.Itoa(1001)
	fmt.Println(id)

	// float to string
	formattedPrice := strconv.FormatFloat(price, 'f', 2, 64)
	fmt.Println(formattedPrice)

}

func mathOperation() {
	fmt.Println(math.Abs(-25.6))
	fmt.Println(math.Ceil(10.3))
	fmt.Println(math.Floor(10.9))
	fmt.Println(math.Round(10.8))
	fmt.Println(math.Max(100, 200))
	fmt.Println(math.Min(10, 20))
	fmt.Println(math.Sqrt(144))
}

func timePKG() {
	now := time.Now()

	fmt.Println("current time:", now)
	fmt.Println("Year:", now.Year())
	fmt.Println("month:", now.Month())
	fmt.Println("Day:", now.Day())

	// format date
	fmt.Println(now.Format("2006-01-02"))
	fmt.Println(now.Format("02-01-2006"))
	fmt.Println(now.Format("2006-01-02 15:04:05"))
}

func parseDateString() {
	dateString := "2026-11-21"

	parseDate, err := time.Parse("2006-01-02", dateString)

	if err != nil {
		fmt.Println("Invalid date:", err)
		return
	}

	fmt.Println(parseDate)
}

func addSubtractTime() {
	now := time.Now()

	tomorrow := now.Add(24 * time.Hour)
	yesterday := now.Add(-24 * time.Hour)

	fmt.Println("Today:", now)
	fmt.Println("Tomorrow:", tomorrow)
	fmt.Println("Yesterday:", yesterday)
}

func calculationDuration() {
	start := time.Now()

	time.Sleep(2 * time.Second)

	end := time.Now()

	duration := end.Sub(start)

	fmt.Println("Duration:", duration)
}

func osPKG() {
	dbHost := os.Getenv("DB_HOST")

	if dbHost == "" {
		dbHost = "localhost"
	}

	fmt.Println("Database Host:", dbHost)

	// set env
	os.Setenv("APP_ENV", "development")

	env := os.Getenv("APP_ENV")

	fmt.Println(env)

}

func readCommandLineArg() {
	fmt.Println("Arguments:", os.Args)
}

func filePathPKG() {
	path := filepath.Join("uploads", "products", "image.png")

	fmt.Println("Path", path)
	fmt.Println("Directory:", filepath.Dir(path))
	fmt.Println("Filename:", filepath.Base(path))
	fmt.Println("Extension:", filepath.Ext(path))
}

type Product struct {
	Name  string
	Price float64
	Qty   int
}

func practicalProject() {
	products := []Product{
		{"  Laptop  ", 70005.53, 2},
		{" Keyboard ", 2400.43, 5},
		{"Mouse", 800.00, 10},
	}

	var totalValue float64

	fmt.Println("INVENTORY REPORTS:")
	fmt.Println(strings.Repeat("-", 40))

	for _, product := range products {
		name := strings.TrimSpace(product.Name)

		value := product.Price * float64(product.Qty)
		totalValue += value

		fmt.Printf(
			"%-12s | Price: %10.2f | Qty: %d | Value: %.2f\n",
			name,
			product.Price,
			product.Qty,
			value,
		)
	}

	fmt.Println(strings.Repeat("-", 40))

	fmt.Printf("Total Inventory Value: %.2f BDT\n", totalValue)

	fmt.Println(
		"Generated At:",
		time.Now().Format("02-01-2006 15:04:05"),
	)
}

func main() {
	// formatString()
	// stringsPKG()
	// strconvPKG()
	// mathOperation()
	// timePackage()
	// parseDateString()
	// addSubtractTime()
	// calculationDuration()
	// osPKG()
	// readCommandLineArg()
	// filePathPKG()
	practicalProject()
}
