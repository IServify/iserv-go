package main

import (
	"context"
	"fmt"
	"log"
	"os"

	"github.com/IServify/iserv-go"
)

func main() {
	ctx := context.Background()

	client, err := iserv.New(
		ctx,
		os.Getenv("ISERV_DOMAIN"),
		os.Getenv("ISERV_USERNAME"),
		os.Getenv("ISERV_PASSWORD"),
	)
	if err != nil {
		log.Fatal(err)
	}

	profile, err := client.Profile.Get(ctx)
	if err != nil {
		_ = client.Close(ctx)
		log.Fatal(err)
	}
	fmt.Printf("Signed in as %s <%s>\n\n", profile.FullName, profile.Email)

	inbox, err := client.Email.List(ctx, iserv.EmailListOptions{Folder: "INBOX", Limit: 5})
	if err != nil {
		_ = client.Close(ctx)
		log.Fatal(err)
	}
	for _, msg := range inbox.Items {
		fmt.Printf("- %s (%s)\n", msg.Subject, msg.From.Email)
	}

	_ = client.Close(ctx)
}
