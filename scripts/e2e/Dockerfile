FROM mcr.microsoft.com/playwright:v1.65.2-noble@sha256:d25b33f3d4d72b7cdc149823ebe8ced8df5d9cd2ceb543cfc92e1bfac071d2e5

RUN npm install --ignore-scripts --no-audit --no-fund --prefix /opt/aimebu-e2e playwright@1.65.2
ENV NODE_PATH=/opt/aimebu-e2e/node_modules
