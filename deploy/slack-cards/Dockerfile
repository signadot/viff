# The card service's image (web/cards): Node and nothing of viff's, so it is not in the runtime image.
# Build via `make cards-docker`; the context is web/cards.
FROM node:22-bookworm-slim
WORKDIR /app
COPY package.json package-lock.json ./
RUN npm ci --omit=dev --ignore-scripts --no-audit --no-fund && npm cache clean --force
COPY card.mjs samples.mjs server.mjs ./
ENV NODE_ENV=production CARDS_ADDR=:9803
USER node
EXPOSE 9803
CMD ["node", "server.mjs"]
