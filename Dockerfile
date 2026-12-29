FROM golang:1.25.5-alpine AS build
WORKDIR /src
COPY go.mod *.go ./
COPY examples ./examples
RUN CGO_ENABLED=0 go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /llm-fixture .

FROM scratch
COPY --from=build /llm-fixture /llm-fixture
USER 65532:65532
EXPOSE 8080
ENTRYPOINT ["/llm-fixture"]
CMD ["-listen", "0.0.0.0:8080", "-scenario", "/fixture/scenario.json"]
