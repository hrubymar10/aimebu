FROM mcr.microsoft.com/playwright:v1.65.1-noble@sha256:1507cbfc550a63a6b7396791ca4f00df17beb56342d2447b3f106c306f525579

RUN npm install --ignore-scripts --no-audit --no-fund --prefix /opt/aimebu-e2e playwright@1.65.1
ENV NODE_PATH=/opt/aimebu-e2e/node_modules
