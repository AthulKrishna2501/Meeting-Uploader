const fs = require("fs");

setInterval(() => {
  const data = fs.readFileSync("large.log", "utf8");
  console.log(process.memoryUsage().rss / 1024 / 1024, "MB");
}, 1000);
