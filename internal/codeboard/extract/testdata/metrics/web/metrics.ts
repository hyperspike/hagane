import client from "prom-client";

export const renders = new client.Counter({ name: "web_renders_total", help: "Pages rendered." });
