FROM gcc:14-bookworm AS build
WORKDIR /src
COPY . .
RUN make && mkdir /out && cp bot /out/

FROM debian:bookworm-slim
RUN apt-get update && apt-get install -y --no-install-recommends libssl3 libstdc++6 ca-certificates && rm -rf /var/lib/apt/lists/*
COPY --from=build /out/bot /usr/local/bin/bot
USER nobody
ENTRYPOINT ["bot"]
