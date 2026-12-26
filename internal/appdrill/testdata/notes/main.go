// Command notes is a small web app with a SQLite database, for tests. Like
// many real apps, it changes its database when it starts.
//
//	notes serve      serve HTTP on :8000
//	notes check URL  exit 0 if URL answers 200 (its health check)
//	notes sleep      do nothing
//	notes exit CODE
//	notes write FILE write a file, then do nothing
//	notes count DIR N
//	                 do nothing if DIR has N files in it, or else exit 1
package main

import (
	"database/sql"
	"fmt"
	"log"
	"net/http"
	"os"
	"strconv"
	"time"

	_ "github.com/ncruces/go-sqlite3/driver"
)

func main() {
	switch os.Args[1] {
	case "serve":
		serve()
	case "check":
		c := http.Client{Timeout: 2 * time.Second}
		resp, err := c.Get(os.Args[2])
		if err != nil {
			log.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			os.Exit(1)
		}
	case "sleep":
		time.Sleep(time.Hour)
	case "write":
		if err := os.WriteFile(os.Args[2], []byte("x"), 0o600); err != nil {
			log.Fatal(err)
		}
		time.Sleep(time.Hour)
	case "count":
		files, err := os.ReadDir(os.Args[2])
		if err != nil || strconv.Itoa(len(files)) != os.Args[3] {
			log.Fatal(len(files), " files, ", err)
		}
		time.Sleep(time.Hour)
	case "exit":
		code, _ := strconv.Atoi(os.Args[2])
		os.Exit(code)
	}
}

func serve() {
	if d, err := time.ParseDuration(os.Getenv("SLOW_START")); err == nil {
		time.Sleep(d)
	}
	db, err := sql.Open("sqlite3", "file:"+os.Getenv("DATABASE")+"?mode=rw")
	if err != nil {
		log.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	for _, q := range []string{"PRAGMA journal_mode=WAL", "CREATE TABLE started (at TEXT)", "INSERT INTO started VALUES (datetime('now'))"} {
		if _, err := db.Exec(q); err != nil {
			log.Fatal(err)
		}
	}
	http.HandleFunc("/health", func(w http.ResponseWriter, _ *http.Request) {
		if err := db.Ping(); err != nil {
			http.Error(w, "no database", http.StatusInternalServerError)
		}
	})
	http.HandleFunc("/notes/{id}", func(w http.ResponseWriter, r *http.Request) {
		var text string
		if err := db.QueryRow("SELECT text FROM notes WHERE id = ?", r.PathValue("id")).Scan(&text); err != nil {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "note: %s, user %d, greeting %s", text, os.Getuid(), os.Getenv("GREETING"))
	})
	// Files that belong to a note, in a folder of their own.
	http.HandleFunc("/files/{name...}", func(w http.ResponseWriter, r *http.Request) {
		data, err := os.ReadFile(os.Getenv("FILES") + "/" + r.PathValue("name"))
		if err != nil {
			http.NotFound(w, r)
			return
		}
		fmt.Fprintf(w, "file: %s", data)
	})
	http.HandleFunc("/save/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := os.WriteFile(os.Getenv("FILES")+"/"+r.PathValue("name"), []byte("new"), 0o600); err != nil {
			http.Error(w, "cannot write", http.StatusInternalServerError)
		}
	})
	http.HandleFunc("/crash", func(http.ResponseWriter, *http.Request) { os.Exit(7) })
	log.Fatal(http.ListenAndServe(":8000", nil))
}
