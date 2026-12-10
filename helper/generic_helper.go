package helper

import (
	"os"
	"strings"
)

func readFile(fileName string) string {
	dat, err := os.ReadFile("/run/secrets/" + fileName)

	if err != nil {
		panic(err)
	}

	return strings.TrimSpace(string(dat))
}
