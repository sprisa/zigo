package main

import (
	"database/sql"

	_ "github.com/sprisa/zigo/sqlite"
	"github.com/sprisa/zigo/sqlite/bench/app"
)

func main() {
	app.Run(func(dbfile string) app.Db {
		db, err := sql.Open("sqlite3", dbfile)
		app.MustBeNil(err)
		return app.NewSqlDb("zigo-sql", db)
	})
}
