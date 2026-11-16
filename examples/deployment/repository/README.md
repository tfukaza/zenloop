# Stock

Stock is a small Go library for reporting inventory available for sale.
`Available` subtracts reserved units from on-hand quantity and clamps negative
results to zero. Inputs represent nonnegative unit counts.

The implementation is in `stock.go`; `stock_test.go` covers ordinary inventory,
fully reserved inventory, and reservations exceeding stock. Run `go test ./...`
in this directory to execute the tests. There are no external dependencies.
