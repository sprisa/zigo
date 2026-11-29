package main

import (
	"slices"

	"github.com/sprisa/zigo/sqlite"
	"github.com/sprisa/zigo/sqlite/bench/app"
)

func main() {
	app.Run(func(dbfile string) app.Db {
		return newDb(dbfile)
	})
}

type dbImpl struct {
	conn *sqlite.Conn
}

var _ app.Db = (*dbImpl)(nil)

func newDb(dbfile string) app.Db {
	conn, err := sqlite.Open(dbfile)
	app.MustBeNil(err)
	return &dbImpl{conn}
}

func (d *dbImpl) DriverName() string {
	return "zigo"
}

func (d *dbImpl) Exec(sqls ...string) {
	for _, s := range sqls {
		d.exec(s)
	}
}

func (d *dbImpl) Begin() {
	d.exec("BEGIN")
}

func (d *dbImpl) Commit() {
	d.exec("COMMIT")
}

func (d *dbImpl) InsertUsers(insertSql string, users []app.User) {
	stmt, err := d.conn.Prepare(insertSql)
	app.MustBeNil(err)
	_, err = sqlite.ExecAll(stmt, slices.Values(users), func(stmt *sqlite.Stmt, u app.User) {
		stmt.BindInt64(1, int64(u.Id))
		stmt.BindInt64(2, app.BindTime(u.Created))
		stmt.BindText(3, u.Email)
		stmt.BindBool(4, u.Active)
	})
	app.MustBeNil(err)
	app.MustBeNil(stmt.Close())
}

func (d *dbImpl) InsertArticles(insertSql string, articles []app.Article) {
	stmt, err := d.conn.Prepare(insertSql)
	app.MustBeNil(err)
	_, err = sqlite.ExecAll(stmt, slices.Values(articles), func(stmt *sqlite.Stmt, u app.Article) {
		stmt.BindInt64(1, int64(u.Id))
		stmt.BindInt64(2, app.BindTime(u.Created))
		stmt.BindInt64(3, int64(u.UserId))
		stmt.BindText(4, u.Text)
	})
	app.MustBeNil(err)
	app.MustBeNil(stmt.Close())
}

func (d *dbImpl) InsertComments(insertSql string, comments []app.Comment) {
	stmt, err := d.conn.Prepare(insertSql)
	app.MustBeNil(err)
	_, err = sqlite.ExecAll(stmt, slices.Values(comments), func(stmt *sqlite.Stmt, u app.Comment) {
		stmt.BindInt64(1, int64(u.Id))
		stmt.BindInt64(2, app.BindTime(u.Created))
		stmt.BindInt64(3, int64(u.ArticleId))
		stmt.BindText(4, u.Text)
	})
	app.MustBeNil(err)
	app.MustBeNil(stmt.Close())
}

func (d *dbImpl) FindUsers(querySql string) []app.User {
	stmt, err := d.conn.Prepare(querySql)
	app.MustBeNil(err)
	more, err := stmt.Step()
	app.MustBeNil(err)
	var users []app.User
	for more {
		user := app.NewUser(
			int(stmt.ColumnInt64(0)),            // id,
			app.UnbindTime(stmt.ColumnInt64(1)), // created,
			stmt.ColumnText(2),                  // email,
			stmt.ColumnInt64(3) != 0,            // active,
		)
		users = append(users, user)
		more, err = stmt.Step()
		app.MustBeNil(err)
	}
	app.MustBeNil(stmt.Close())
	return users
}

func (d *dbImpl) FindArticles(querySql string) []app.Article {
	stmt, err := d.conn.Prepare(querySql)
	app.MustBeNil(err)
	more, err := stmt.Step()
	app.MustBeNil(err)
	var articles []app.Article
	for more {
		article := app.NewArticle(
			int(stmt.ColumnInt64(0)),            // id,
			app.UnbindTime(stmt.ColumnInt64(1)), // created,
			int(stmt.ColumnInt64(2)),            // userId,
			stmt.ColumnText(3),                  // text,
		)
		articles = append(articles, article)
		more, err = stmt.Step()
		app.MustBeNil(err)
	}
	app.MustBeNil(stmt.Close())
	return articles
}

func (d *dbImpl) FindUsersArticlesComments(querySql string, params []any) ([]app.User, []app.Article, []app.Comment) {
	stmt, err := d.conn.Prepare(querySql)
	app.MustBeNil(err)
	for ip, p := range params {
		stmt.BindText(ip+1, p.(string))
	}
	more, err := stmt.Step()
	app.MustBeNil(err)
	// collections
	var users []app.User
	userIndexer := make(map[int]int)
	var articles []app.Article
	articleIndexer := make(map[int]int)
	var comments []app.Comment
	commentIndexer := make(map[int]int)
	for more {
		user := app.NewUser(
			int(stmt.ColumnInt64(0)),            // id,
			app.UnbindTime(stmt.ColumnInt64(1)), // created,
			stmt.ColumnText(2),                  // email,
			stmt.ColumnInt64(3) != 0,            // active,
		)
		article := app.NewArticle(
			int(stmt.ColumnInt64(4)),            // id,
			app.UnbindTime(stmt.ColumnInt64(5)), // created,
			int(stmt.ColumnInt64(6)),            // userId,
			stmt.ColumnText(7),                  // text,
		)
		comment := app.NewComment(
			int(stmt.ColumnInt64(8)),            // id,
			app.UnbindTime(stmt.ColumnInt64(9)), // created,
			int(stmt.ColumnInt64(10)),           // articleId,
			stmt.ColumnText(11),                 // text,
		)
		_, ok := userIndexer[user.Id]
		if !ok {
			userIndexer[user.Id] = len(users)
			users = append(users, user)
		}
		_, ok = articleIndexer[article.Id]
		if !ok {
			articleIndexer[article.Id] = len(articles)
			articles = append(articles, article)
		}
		_, ok = commentIndexer[comment.Id]
		if !ok {
			commentIndexer[comment.Id] = len(comments)
			comments = append(comments, comment)
		}
		more, err = stmt.Step()
		app.MustBeNil(err)
	}
	app.MustBeNil(stmt.Close())
	return users, articles, comments
}

func (d *dbImpl) Close() {
	err := d.conn.Close()
	app.MustBeNil(err)
}

func (d *dbImpl) exec(sql string) {
	app.MustBeNil(d.conn.Exec(sql))
}
