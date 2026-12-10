module github.com/cubrid-lab/cubrid-go/dialector

go 1.21

require (
	github.com/cubrid-lab/cubrid-go v0.3.1-0.20261210115717-cee771f47b31
	gorm.io/gorm v1.31.2
)

require (
	github.com/jinzhu/inflection v1.0.0 // indirect
	github.com/jinzhu/now v1.1.5 // indirect
	golang.org/x/text v0.20.0 // indirect
)

// Build against the driver in this repository. Consumers ignore this
// directive: before tagging dialector/vX.Y.Z, raise the requirement above to
// a cubrid-go release that no longer contains this package, or the import
// github.com/cubrid-lab/cubrid-go/dialector becomes ambiguous.
replace github.com/cubrid-lab/cubrid-go => ../
