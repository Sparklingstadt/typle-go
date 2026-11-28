// Command typle-sid-link is typle-r's npm run sid:link in Go: typle-sid-link <sub> <account_id> links a Sparklingstadt ID
// (its sub, with or without sid:) to the account of another login, against DATABASE_URL. See store.LinkSid for what is
// refused.
package main

import (
	"context"
	"fmt"
	"log"
	"net/url"
	"os"

	"github.com/sparklingstadt/typle-go/server/internal/store"
)

var messages = map[string]string{
	"linked":         "ひも付けました。",
	"subLinked":      "この Sparklingstadt ID は、もうほかのアカウントにひも付いています。",
	"accountLinked":  "このアカウントには、もうほかの Sparklingstadt ID がひも付いています。",
	"accountMissing": "ひも付け先のアカウントが見つかりません。アカウント ID を確かめてください。",
	"accountInvalid": "ひも付け先は github:<数字> か password:<UUID> のアカウントにしてください。",
	"accountEmpty":   "ひも付け先のアカウントに保存したデータがありません。アカウント ID を確かめてください。",
	"sidHasData":     "この Sparklingstadt ID のアカウント（sid:<sub>）に、もう保存したデータがあります。ひも付けると読めなくなるため断りました。",
}

// databaseLabel names the database as host[:port]/name, without the user or password, so that the result says which
// database was written to.
func databaseLabel(connection string) string {
	parsed, err := url.Parse(connection)
	if err != nil {
		return "?"
	}
	return parsed.Host + parsed.Path
}

func main() {
	if len(os.Args) != 3 {
		log.Fatal("使い方: typle-sid-link <sub> <account_id>（sub は sid: 付きでもよい）")
	}
	sub, ok := store.ParseSub(os.Args[1])
	if !ok {
		log.Fatal("使い方: typle-sid-link <sub> <account_id>（sub は sid: 付きでもよい）")
	}
	connection := os.Getenv("DATABASE_URL")
	if connection == "" {
		log.Fatal("DATABASE_URL を設定してください。")
	}
	db, err := store.OpenApp(context.Background(), connection)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	answer, err := db.LinkSid(context.Background(), sub, os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("%s（sid:%s → %s、DB: %s）\n", messages[answer], sub, os.Args[2], databaseLabel(connection))
	if answer != "linked" {
		os.Exit(1)
	}
}
