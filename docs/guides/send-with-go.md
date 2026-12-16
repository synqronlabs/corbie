---
title: Send emails with Go
description: Learn how to send your first email from Go with the corbie-go SDK.
sidebar:
  order: 1
---

The [`corbie-go`](https://github.com/synqronlabs/corbie-go) SDK submits
messages to the Corbie submission endpoint: it negotiates `STARTTLS`,
authenticates with your listener credential, and returns the server's
`messageRef` once a message is accepted.

This guide shows a program you can drop into any Go module. The
[Go CLI examples](https://github.com/synqronlabs/corbie-examples/tree/main/go/cli)
implement every Corbie mail action with the same SDK, each as its own command.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- A **Go toolchain** (Go 1.27 or later; the SDK requires Go 1.27.0).

## Guide

1. **Install the SDK**

   ```bash
   go get github.com/synqronlabs/corbie-go/v2
   ```

2. **Configure your credentials**

   Store the values from the dashboard in a `.env` file next to your program. Go
   does not load `.env` files on its own; the example ships a small loader, or use
   any loader you already prefer.

   ```bash title=".env"
   # The submission endpoint shown in the dashboard.
   CORBIE_HOST=@@SMTP_SUBMISSION_HOST@@
   CORBIE_PORT=@@SMTP_SUBMISSION_PORT@@

   # The submission listener credential. The secret is shown only once.
   CORBIE_USERNAME=crb_tx_ab12cd34ef56
   CORBIE_SECRET=replace-me

   # A sender on a verified, granted sending domain.
   CORBIE_MAIL_FROM=noreply@your-domain.example
   ```

3. **Send an email**

   ```go title="main.go"
   package main

   import (
    "context"
    "fmt"
    "log"
    "os"

    "github.com/synqronlabs/corbie-go/v2/mail"
   )

   func main() {
    client, err := mail.New(
     mail.WithAddress(os.Getenv("CORBIE_HOST"), mail.DefaultAddressPort),
     mail.WithCredentials(os.Getenv("CORBIE_USERNAME"), os.Getenv("CORBIE_SECRET")),
    )
    if err != nil {
     log.Fatal(err)
    }
    defer client.Close()

    // Setting both a text and an HTML body sends multipart/alternative, which
    // improves deliverability compared with HTML-only mail.
    result, err := client.Send(context.Background(), mail.NewMessage().
     From(os.Getenv("CORBIE_MAIL_FROM")).
     To("you@example.com").
     Subject("Hello from Corbie").
     Text("This message was sent with the Corbie Go SDK.").
     HTML("<p>This message was sent with the Corbie Go SDK.</p>"))
    if err != nil {
     log.Fatal(err)
    }

    // messageRef is the durable record of the accepted message.
    fmt.Printf("Accepted as %s\n", result.MessageRef)
   }
   ```

   ```bash
   go run .
   ```

   Each example command builds its own client, passes a context, and closes the
   client with `defer`. A failed send returns an error; a successful one returns
   the server's `messageRef` and the accepted message text.

## Examples

- [Go CLI examples](https://github.com/synqronlabs/corbie-examples/tree/main/go/cli): Every mail action as a go run command.
- [Send an email](https://github.com/synqronlabs/corbie-examples/blob/main/go/cli/send_email.go): The command this guide is based on.
- [Gin REST API](https://github.com/synqronlabs/corbie-examples/tree/main/go/gin): The same actions behind HTTP handlers.

The full example also covers `text/template` and `html/template` rendered
bodies, attachments with `cid:` images, `DELIVERBY` delivery deadlines,
pre-serialized raw messages, spam/ham feedback, and one-click unsubscribe.
