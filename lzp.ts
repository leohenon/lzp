import { spawn } from "node:child_process";
import type { ExtensionAPI } from "@earendil-works/pi-coding-agent";

export default function (pi: ExtensionAPI) {
	pi.registerCommand("lzp", {
		description: "Jump to another Pi session in tmux",
		handler: async (_args, ctx) => {
			if (!process.env.TMUX) {
				ctx.ui.notify("/lzp needs Pi to be running inside tmux", "error");
				return;
			}
			spawn("tmux", ["display-popup", "-E", "-B", "-w", "90%", "-h", "90%", "lzp", "--popup"], {
				stdio: "ignore",
				detached: true,
			})
				.on("error", (err) => ctx.ui.notify(`/lzp: ${err.message}`, "error"))
				.unref();
		},
	});
}
