---
title: Send emails with Spring Boot
description: Learn how to send your first email from a Spring Boot controller with the sh.corbie:mail SDK.
sidebar:
  order: 2
---

Send email from a Spring Boot API with the `sh.corbie:mail` SDK. Each
controller builds its own `SmtpConfig` from configuration, so a controller file
can be copied on its own.

This guide shows the controller and how to call it. The
[Spring Boot examples](https://github.com/synqronlabs/corbie-examples/tree/main/java/spring-boot)
implement every Corbie mail action as its own REST endpoint.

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
       implementation("org.springframework.boot:spring-boot-starter-web")
       implementation("sh.corbie:mail:4.0.0")
   }
   ```

   ```xml title="Maven"
   <dependencies>
     <dependency>
       <groupId>org.springframework.boot</groupId>
       <artifactId>spring-boot-starter-web</artifactId>
     </dependency>
     <dependency>
       <groupId>sh.corbie</groupId>
       <artifactId>mail</artifactId>
       <version>4.0.0</version>
     </dependency>
   </dependencies>
   ```

2. **Configure your credentials**

   Spring reads the values from the environment or from a `.env` file imported as
   properties.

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

   ```properties title="src/main/resources/application.properties"
   # Load the same KEY=VALUE .env file the other stacks use.
   spring.config.import=optional:file:./.env[.properties]

   server.port=${PORT:3000}
   ```

3. **Send an email**

   ```java title="src/main/java/app/SendEmailController.java"
   import sh.corbie.mail.SendResult;
   import sh.corbie.mail.SmtpClient;
   import sh.corbie.mail.SmtpConfig;
   import sh.corbie.mail.model.MailBuilder;
   import org.springframework.beans.factory.annotation.Value;
   import org.springframework.web.bind.annotation.PostMapping;
   import org.springframework.web.bind.annotation.RequestBody;
   import org.springframework.web.bind.annotation.RestController;

   import java.io.IOException;
   import java.util.Map;

   @RestController
   public class SendEmailController {

       @Value("${CORBIE_HOST:}")
       private String host;

       @Value("${CORBIE_PORT:@@SMTP_SUBMISSION_PORT@@}")
       private int port;

       @Value("${CORBIE_USERNAME:}")
       private String username;

       @Value("${CORBIE_SECRET:}")
       private String secret;

       @Value("${CORBIE_MAIL_FROM:}")
       private String mailFrom;

       public record SendEmailRequest(String to, String subject, String text) {
       }

       @PostMapping("/api/send-email")
       public Map<String, String> send(@RequestBody SendEmailRequest request) throws IOException {
           // SmtpClient is AutoCloseable: try-with-resources quits the session.
           try (SmtpClient client = SmtpClient.connect(smtpConfig())) {
               SendResult result = client.send(MailBuilder.create()
                       .from(mailFrom)
                       .to(request.to())
                       .subject(request.subject())
                       .textBody(request.text())
                       .build());
               return Map.of("messageRef", result.messageRef());
           }
       }

       private SmtpConfig smtpConfig() {
           return SmtpConfig.builder()
                   .host(host)
                   .port(port)
                   .startTls()
                   .credentials(username, secret)
                   .build();
       }
   }
   ```

   Start the server and call the endpoint:

   ```bash
   ./gradlew bootRun
   ```

   ```bash
   curl -s localhost:3000/api/send-email \
     -H 'Content-Type: application/json' \
     -d '{"to":"you@example.com","subject":"Hello","text":"Hi from Corbie"}'
   ```

   A successful send returns the server's `messageRef`. `SmtpException` means the
   server rejected or dropped the session; an `IOException` means the connection
   itself failed.

## Examples

- [Spring Boot examples](https://github.com/synqronlabs/corbie-examples/tree/main/java/spring-boot): Every example as a REST endpoint, with a JSON index.
- [Send an email](https://github.com/synqronlabs/corbie-examples/blob/main/java/spring-boot/src/main/java/sh/corbie/examples/springboot/api/SendEmailController.java): The controller this guide is based on.

The full example also covers plain Java template methods, attachments with
`cid:` images, `DELIVERBY` delivery deadlines, pre-serialized raw messages,
spam/ham feedback, a signup one-time-code flow, MIME parsing, and one-click
unsubscribe.
