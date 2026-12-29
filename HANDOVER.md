# Übergabe: gepinntes llm-fixture-Image für Hans (später: OpenChat)

Das öffentliche Image ist veröffentlicht und verifiziert. Für Testläufe wird
ausschließlich das unten gepinnte Image verwendet (Version **und** Digest).
**Nicht produktiv deployen.** Die Fixture ist ein unauthentifizierter
Testserver — nur in isolierten Testnetzen, nur mit synthetischen Daten,
niemals mit echten Providern, Zugangsdaten oder Nutzerdaten.

Gepinntes Image (v0.1.0):

    ghcr.io/all-the-rest/llm-fixture:v0.1.0@sha256:a5314b970658b90c84c477268ed421920ac2a8ca8ef56c9149a2e5458a3b4b69

- Multiarch-Index (`linux/amd64` + `linux/arm64`), Commit-Tag
  `sha-81d93089bbb27bb92fdbf7d1073e055a0ad033ad`, kein `latest`-Tag.
- Öffentlich ohne Login pullbar (im Release-Workflow anonym per Digest/Tag
  gezogen und per Digest gegen die synthetischen HTTP-Smokes getestet;
  Package-Einstellungen zeigen „public“).
- Details: `README.md` (Abschnitt „Published image“), `examples/compose.yaml`.

## Übergabeprompt für Hans

Kopiere den folgenden Block als Aufgabe an Hans (später analog an OpenChat):

```text
Aufgabe: Nutze die llm-fixture als gepinntes Public-Image in deinen Testläufen.

Image (version+digest gepinnt, niemals :latest oder nur ein Tag):
  ghcr.io/all-the-rest/llm-fixture:v0.1.0@sha256:a5314b970658b90c84c477268ed421920ac2a8ca8ef56c9149a2e5458a3b4b69

1. Starte die Fixture wie in
   https://github.com/all-the-rest/llm-fixture/blob/main/examples/compose.yaml
   beschrieben: read_only: true, cap_drop: [ALL],
   security_opt: [no-new-privileges:true], user 65532:65532 (Nonroot),
   Scenario-JSON read-only mounten, KEINE Ports veröffentlichen, nur auf
   einem internen Docker-Netz (internal: true) zusammen mit deinem
   Testclient. Kein Internet für den Client, kein Fallback auf echte
   Provider, keine echten Zugangsdaten oder Nutzerdaten.
2. Aktiviere vor dem ersten Request /readyz mit endlicher Deadline ab.
   Das Scratch-Image hat keine Shell — kein shell-basierter Healthcheck.
3. Provider-Basis-URLs auf die Fixture setzen (Dummy-Key, z. B.
   „fixture-only“; die Fixture ignoriert Authentifizierung):
   - OpenAI Chat Completions: http://llm-fixture:8080/v1
     (du hängst /chat/completions an)
   - Anthropic: http://llm-fixture:8080
     (du hängst /v1/messages an)
   Ersetze „llm-fixture“ durch den docker-internen Service-/Containernamen
   deines Testnetzes. Explizit konfigurieren und jeden Fallback auf einen
   echten Provider verhindern.
4. Nur synthetische Szenarien (Schema: README „Scenario version 1“ in
   https://github.com/all-the-rest/llm-fixture). Eine Instanz = eine
   Szenario-Ausführung; zum Zurücksetzen Instanz neu starten, kein
   Reset-Endpunkt. Pro parallelem Worker eigene Instanz.
5. Asserte nach dem Lauf zusätzlich den Fixture-Zustand:
   GET /_fixture/state muss remaining=0 und mismatches=0 zeigen
   (consumed = Anzahl der verbrachten Schritte). Request-Bodies werden
   nicht gespeichert.
6. Nicht produktiv deployen. Die Fixture ist ein Testserver ohne
   Authentifizierung und darf niemals öffentlich exponiert werden.
7. Wenn ein neuer Release nötig ist: die Version, nicht den Digest
   erraten. Aktualisiere die Referenz erst, wenn README/GitHub-Release
   von all-the-rest/llm-fixture den neuen Digest dokumentieren, und
   pinne dann wieder Tag+Digest gemeinsam.
```

## Später: OpenChat

Derselben Prompt unverändert an OpenChat übergeben. OpenChat nutzt nur die
dienstinternen Basis-URLs (`/v1` für OpenAI-kompatible Endpunkte, ohne
`/v1`-Präfix für Anthropic — exakt wie oben) und ersetzt den Service-Namen
`llm-fixture` durch den eigenen internen Namen. Am Sicherheitsrahmen ändert
sich nichts: internes Netz, read-only, Nonroot, `cap_drop: [ALL]`, keine
veröffentlichten Ports, keine echten Provider oder Daten.
