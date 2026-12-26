# board

A small message board for a LAN party: posts, answers, markdown, photos, pins.

    go build
    ./board

Then open `http://<your-ip>:8080`. Options:

    ./board -addr :80 -db board.db -title "LAN Party"

The title and the accent colour can be set with environment variables
(`-title` wins over `TITLE`):

    TITLE="LAN Party" COLOR="#2563eb" ./board

With Docker (every push to `main` builds the image):

    docker run -d --name board -p 8080:8080 -v board:/data \
      -e TZ=Europe/Berlin -e TITLE="LAN Party" -e ADMIN_PASSWORD=secret \
      ghcr.io/janstuemmel/board:latest

`TZ` sets the time zone of the dates, without it they are in UTC. The database
is in the volume, at `/data/board.db`.

Everything, including photos, is stored in `board.db`. To back up, stop the
server and copy that file.

New posts, answers and changes show up live, without reloading (Server-Sent
Events). When the tab is not in use, its title blinks if someone else writes.

There are no accounts: names are not checked, and everyone can pin posts.
Editing and deleting works only from the browser that wrote the post or answer.

Admins can edit and delete everything. Set a password to enable this:

    ADMIN_PASSWORD=secret ./board

Admins enter it under "Admin" in the name dialog (click the name at the top).
