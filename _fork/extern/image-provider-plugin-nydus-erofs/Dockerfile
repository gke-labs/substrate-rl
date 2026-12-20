# Copyright 2026 The Agent Substrate Authors
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

FROM golang:1.27.3-bookworm@sha256:5c3e9b43cfd3bb95c7937462e29d87ada57b481a96fa23ad0eb61778d7a00110 AS build
WORKDIR /src
COPY _fork/extern/image-provider-plugin /src/_fork/extern/image-provider-plugin
COPY _fork/extern/image-provider-plugin-nydus-erofs /src/_fork/extern/image-provider-plugin-nydus-erofs
WORKDIR /src/_fork/extern/image-provider-plugin-nydus-erofs
RUN CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o /out/image-provider-nydus-erofs .

FROM gcr.io/distroless/static-debian13:latest@sha256:15f8637509792e05b97d83451b0b6ccfa4abd548f997e406ac1e72c87fe1fa78
COPY --from=build /out/image-provider-nydus-erofs /usr/local/bin/image-provider-nydus-erofs
ENTRYPOINT ["/usr/local/bin/image-provider-nydus-erofs"]
