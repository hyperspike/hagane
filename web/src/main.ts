import { createApp } from "vue";
import App from "./App.vue";
import { router } from "./router";
import "./lib/readonly";
import "./lib/stepupState";
import { loadSession } from "./lib/session";
import "./lib/theme";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/markdown.css";

void loadSession();
createApp(App).use(router).mount("#app");
