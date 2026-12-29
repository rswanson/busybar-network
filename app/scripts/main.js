// This app is the "Network speed" entry in the Apps list of the bar. The Go program draws the
// rates over the text below. Before each picture, it removes the "waiting" element. If the element
// does not exist, this script does not run, and the program draws nothing.
const interval = 1000; // milliseconds

function line(id, y, text, color) {
    return { id: id, type: "text", x: 36, y: y, align: "top_mid", font: "small", text: text, color: color };
}

function draw() {
    fetch("http://localhost/api/display/draw", {
        method: "POST",
        body: JSON.stringify({
            application_name: "app.rswanson.network_speed",
            priority: 60, // the same as in frame.go
            elements: [
                line("title", -1, "Network speed", "#40C8FFFF"),
                line("waiting", 7, "Waiting...", "#909090FF")
            ]
        })
    }).catch((err) => console.error("draw: " + err));
}

draw();
const timer = setInterval(draw, interval);

// The app ends when the timer and the listener end. Then the bar removes the picture.
const unbind = listen("input", (event) => {
    if (event.key === "back" && event.action === "short") {
        clearInterval(timer);
        setTimeout(unbind, 0);
    }
});
