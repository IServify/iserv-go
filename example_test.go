package iserv_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/IServify/iserv-go"
)

func ExampleNew() {
	ctx := context.Background()
	client, err := iserv.New(
		ctx,
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(newMockIServMux("", nil))),
	)
	if err != nil {
		fmt.Println("login error:", err)
		return
	}
	defer func() { _ = client.Close(ctx) }()

	profile, err := client.Profile.Get(ctx)
	if err != nil {
		fmt.Println("profile error:", err)
		return
	}
	fmt.Printf("%s <%s>\n", profile.FullName, profile.Email)
	// Output:
	// Alice Example <alice@school.example>
}

func ExampleEmailService_All() {
	ctx := context.Background()
	client, err := iserv.New(
		ctx,
		"school.example.de",
		"alice",
		"secret",
		iserv.WithHTTPTransport(handlerTransport(newMockIServMux("", nil))),
	)
	if err != nil {
		fmt.Println("login error:", err)
		return
	}
	defer func() { _ = client.Close(ctx) }()

	for msg, err := range client.Email.All(ctx, iserv.EmailListOptions{Folder: "INBOX", Limit: 10}) {
		if err != nil {
			fmt.Println("error:", err)
			return
		}
		fmt.Println(msg.UID, msg.Subject)
	}
	// Output:
	// 101 Welcome
	// 102 Schedule
}

func ExampleErrorCode() {
	_, err := iserv.NewUnauthenticated("http://localhost", "alice", "secret")
	if errors.Is(err, iserv.ErrInvalidDomain) {
		fmt.Println("code:", iserv.ErrorCode(err))
	}
	// Output:
	// code: insecure_scheme
}
