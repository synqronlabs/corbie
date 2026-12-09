---
title: Send emails with Java
description: Learn how to send your first email from Java with the sh.corbie:mail SDK.
sidebar:
  order: 1
---

The `sh.corbie:mail` SDK submits messages to the Corbie submission endpoint:
it negotiates `STARTTLS`, authenticates with your listener credential, and returns
the server's `messageRef` once a message is accepted.

This guide shows a program you can drop into any Java project. The
[Java examples](https://github.com/synqronlabs/corbie-examples/tree/main/java/plain)
implement every Corbie mail action with the same SDK.

## Prerequisites

- A submission listener **credential**. Its username and secret are the SMTP
  credentials your application authenticates with. See
  [Create a submission credential](create-a-listener-credential.md).
- A **verified sending domain** granted to that listener, and a sender address
  on it such as `noreply@example.com`. See
  [Domains and sending policies](../concepts/domains/README.md).
- **Java 17 or later**.

## Guide

1. **Install the SDK**

   ```kotlin title="Gradle"
   dependencies {
       implementation("sh.corbie:mail:4.0.0")
   }
   ```

   ```xml title="Maven"
   <dependency>
     <groupId>sh.corbie</groupId>
     <artifactId>mail</artifactId>
     <version>4.0.0</version>
   </dependency>
   ```

2. **Configure your credentials**

   Store the values from the dashboard in a `.env` file next to your program.
   Java does not load `.env` files on its own; the example ships a small loader,
   or use any loader you already prefer.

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

   ```java title="SendEmail.java"
   import sh.corbie.mail.SendResult;
   import sh.corbie.mail.SmtpClient;
   import sh.corbie.mail.SmtpConfig;
   import sh.corbie.mail.model.Mail;
   import sh.corbie.mail.model.MailBuilder;

   public class SendEmail {

       public static void main(String[] args) throws Exception {
           SmtpConfig config = SmtpConfig.builder()
                   .host(System.getenv("CORBIE_HOST"))
                   .port(Integer.parseInt(System.getenv().getOrDefault("CORBIE_PORT", "@@SMTP_SUBMISSION_PORT@@")))
                   .startTls()
                   .credentials(System.getenv("CORBIE_USERNAME"), System.getenv("CORBIE_SECRET"))
                   .build();

           // Setting both bodies sends multipart/alternative, which improves
           // deliverability compared with HTML-only mail.
           Mail mail = MailBuilder.create()
                   .from(System.getenv("CORBIE_MAIL_FROM"))
                   .to("you@example.com")
                   .subject("Hello from Corbie")
                   .textBody("This message was sent with the Corbie Java SDK.")
                   .htmlBody("<p>This message was sent with the Corbie Java SDK.</p>")
                   .build();

           // SmtpClient is AutoCloseable: try-with-resources quits the session.
           try (SmtpClient client = SmtpClient.connect(config)) {
               SendResult result = client.send(mail);
               System.out.println("Accepted as " + result.messageRef());
           }
       }
   }
   ```

   Run it with the Gradle wrapper from the example directory:

   ```bash
   ./gradlew run --args="send-email you@example.com"
   ```

   A successful send returns the server's `messageRef`. `SmtpException` means the
   server rejected or dropped the session; an `IOException` means the connection
   itself failed.

## Examples

- [Java CLI examples](https://github.com/synqronlabs/corbie-examples/tree/main/java/plain): Every mail action as a Gradle command.
- [Send an email](https://github.com/synqronlabs/corbie-examples/blob/main/java/plain/src/main/java/sh/corbie/examples/plain/examples/SendEmailExample.java): The program this guide is based on.
- [Spring Boot API](https://github.com/synqronlabs/corbie-examples/tree/main/java/spring-boot): The same actions behind REST endpoints.

The full example also covers plain Java template methods, attachments with
`cid:` images, `DELIVERBY` delivery deadlines, pre-serialized raw messages,
spam/ham feedback, MIME parsing, and one-click unsubscribe.
