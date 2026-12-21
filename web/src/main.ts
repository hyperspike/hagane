import { createApp } from "vue";
import App from "./App.vue";
import { router } from "./router";
import "./lib/theme";
import "./styles/tokens.css";
import "./styles/base.css";

createApp(App).use(router).mount("#app");
