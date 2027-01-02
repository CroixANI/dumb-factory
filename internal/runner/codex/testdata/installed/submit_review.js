const tool = ALL_TOOLS.find((candidate) => candidate.name.includes("submit_review"));
const reply = await tools[tool.name]({ verdict: "approve", summary: "Synthetic summary.", comments: [] });
text(JSON.stringify(reply));
