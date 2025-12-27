const fs = require("fs");

setInterval(() => {
  let data = fs.readFileSync("large.log", "utf8");
  console.log(process.memoryUsage().heapUsed / 1024 / 1024, "MB");
  data = null
}, 1000);
 o