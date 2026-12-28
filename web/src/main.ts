import { createApp } from "vue";
import App from "./App.vue";
import { api } from "./api/client";
import { reauth } from "./lib/reauth";
import { router } from "./router";
import "./lib/readonly";
import "./lib/stepupState";
import { loadSession } from "./lib/session";
import "./lib/theme";
import "./styles/tokens.css";
import "./styles/base.css";
import "./styles/markdown.css";

// Sensitive writes ask for a passkey, and are repeated once it answers.
api.use(reauth);
void loadSession();
createApp(App).use(router).mount("#app");
