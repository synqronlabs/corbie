---
title: Send emails with Gin
description: Learn how to send your first email from a Gin handler with the corbie-go SDK.
sidebar:
  order: 2
---

Send email from a Gin API with the
[`corbie-go`](https://github.com/synqronlabs/corbie-go) SDK. Each handler
builds its own client from the environment and closes it with `defer`, so every
request uses current credentials.

This guide shows the handler and how to call it. The
[Gin examples](https://github.com/synqronlabs/corbie-examples/tree/main/go/gin)
implement every Corbie mail action as its own endpoint.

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
   go get github.com/gin-gonic/gin github.com/synqronlabs/corbie-go/v2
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

   ```go title="send_email.go"
   type sendEmailRequest struct {
    To      string `json:"to"`
    Subject string `json:"subject"`
    Text    string `json:"text"`
   }

   // handleSendEmail sends a plain text email.
   func handleSendEmail(c *gin.Context) {
    var req sendEmailRequest
    if err := c.ShouldBindJSON(&req); err != nil {
     c.JSON(http.StatusBadRequest, gin.H{"error": "invalid JSON body"})
     return
    }

    client, err := mail.New(
     mail.WithAddress(os.Getenv("CORBIE_HOST"), mail.DefaultAddressPort),
     mail.WithCredentials(os.Getenv("CORBIE_USERNAME"), os.Getenv("CORBIE_SECRET")),
    )
    if err != nil {
     c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
     return
    }
    defer client.Close()

    // c.Request.Context() is canceled when the client disconnects.
    result, err := client.Send(c.Request.Context(), mail.NewMessage().
     From(os.Getenv("CORBIE_MAIL_FROM")).
     To(req.To).
     Subject(req.Subject).
     Text(req.Text))
    if err != nil {
     c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
     return
    }

    c.JSON(http.StatusOK, gin.H{"messageRef": result.MessageRef})
   }
   ```

   Register the handler and run the server:

   ```go
   router := gin.Default()
   router.POST("/api/send-email", handleSendEmail)
   router.Run(":3000")
   ```

   ```bash
   go run .
   ```

   ```bash
   curl -s localhost:3000/api/send-email \
     -H 'Content-Type: application/json' \
     -d '{"to":"you@example.com","subject":"Hello","text":"Hi from Corbie"}'
   ```

## Examples

- [Gin REST API examples](https://github.com/synqronlabs/corbie-examples/tree/main/go/gin): Every example behind an HTTP handler, with a JSON index.
- [Send an email](https://github.com/synqronlabs/corbie-examples/blob/main/go/gin/send_email.go): The handler this guide is based on.

The full example also covers `text/template` and `html/template` rendered
bodies, attachments with `cid:` images, `DELIVERBY` delivery deadlines,
pre-serialized raw messages, spam/ham feedback, a signup one-time-code flow,
and one-click unsubscribe.
