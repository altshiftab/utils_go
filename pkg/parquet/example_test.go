package parquet_test

import (
	"fmt"
	"os"

	"github.com/altshiftab/utils_go/pkg/parquet"
)

// The names of the rows that have a kind, read a row group at a time.
func Example() {
	handle, err := os.Open("testdata/arrow_small.parquet")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = handle.Close() }()

	information, err := handle.Stat()
	if err != nil {
		fmt.Println(err)
		return
	}

	file, err := parquet.Open(handle, information.Size())
	if err != nil {
		fmt.Println(err)
		return
	}

	name, _ := file.Lookup("name")
	kind, _ := file.Lookup("kind")

	for group := range file.RowGroups {
		names, err := file.ReadColumn(group, name)
		if err != nil {
			fmt.Println(err)
			return
		}
		kinds, err := file.ReadColumn(group, kind)
		if err != nil {
			fmt.Println(err)
			return
		}

		for row := range min(names.Len(), 3) {
			if kinds.Null != nil && kinds.Null[row] {
				fmt.Printf("%s has no kind\n", names.ByteArrays[row])
				continue
			}
			fmt.Printf("%s is of %s\n", names.ByteArrays[row], kinds.ByteArrays[row])
		}
	}

	// Output:
	// row-0 has no kind
	// row-1 is of kind-1
	// row-2 is of kind-2
}
