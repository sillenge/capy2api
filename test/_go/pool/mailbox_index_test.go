package pool

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"testing"
)

func TestMailboxIndexHeaders(t *testing.T) {
	header := "From: Example <a@example.test>\r\nSubject: =?UTF-8?B?5L2g5aW9?=\r\n\r\n"
	raw := fmt.Sprintf("* 1 FETCH (FLAGS (\\Seen) INTERNALDATE \" 2-Jan-2025 14:00:00 +0800\" RFC822.SIZE 123 BODY[HEADER.FIELDS (FROM SUBJECT)]<0> {%d}\r\n%s UID 27)\r\n", len(header), header) +
		"* 2 FETCH (FLAGS (\\Seen))\r\n" +
		"* 3 FETCH (UID 30 INTERNALDATE \"03-Jan-2025 14:00:00 +0800\" RFC822.SIZE 222 FLAGS () BODY[HEADER.FIELDS (FROM SUBJECT)]<0> {2}\r\n\r\n)\r\nA1234 OK done\r\n"
	rows, err := parseMailIndex([]byte(raw), "INBOX", "42")
	if err != nil || len(rows) != 2 {
		t.Fatalf("%+v: %v", rows, err)
	}
	a, b := rows[0], rows[1]
	if a.Subject != "你好" || a.From != "a@example.test" || a.UID != "27" || a.Folder != "INBOX" || a.Validity != "42" || !a.Seen || a.Size != 123 || b.Seen || b.From != "" || b.UID != "30" || b.Received-a.Received != 86400000 {
		t.Fatalf("%+v", rows)
	}
	if _, err := parseMailIndex([]byte("* 1 FETCH (BODY[HEADER.FIELDS (FROM SUBJECT)] {20}\r\nshort"), "INBOX", "42"); err == nil {
		t.Fatal("accepted truncated literal")
	}
}

func TestMailboxIndexReadOnlyWindow(t *testing.T) {
	client, server := net.Pipe()
	defer client.Close()
	reader := newMailboxReader(t.Context(), &mailboxConfig{Folders: []string{"Empty", "INBOX"}}, nil)
	reader.conn = client
	reader.rd = bufio.NewReader(client)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer server.Close()
		in := bufio.NewReader(server)
		for _, step := range []struct{ command, reply string }{
			{`EXAMINE "Empty"`, "* 0 EXISTS\r\n* OK [UIDVALIDITY 20] valid\r\n"},
			{`EXAMINE "INBOX"`, "* 75 EXISTS\r\n* OK [UIDVALIDITY 21] valid\r\n"},
			{"FETCH 26:75 (UID FLAGS INTERNALDATE RFC822.SIZE BODY.PEEK[HEADER.FIELDS (FROM SUBJECT)]<0.4096>)", "* 75 FETCH (UID 90 INTERNALDATE \"15-Dec-2026 12:00:00 +0000\" RFC822.SIZE 14 FLAGS ())\r\n"},
		} {
			line, err := in.ReadString('\n')
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			if err != nil || cmd != step.command {
				t.Errorf("command %q, error %v", cmd, err)
				return
			}
			fmt.Fprintf(server, "%s%s OK done\r\n", step.reply, tag)
		}
	}()
	idx, err := reader.index()
	client.Close()
	<-done
	if err != nil || len(idx.Messages) != 1 || idx.Messages[0].Folder != "INBOX" || idx.Messages[0].Validity != "21" {
		t.Fatalf("%+v: %v", idx, err)
	}
}

func TestMailboxMessageView(t *testing.T) {
	for _, tc := range []struct{ raw, want string }{
		{"Content-Type: text/html\r\n\r\n<script>ignored</script><p>A &amp; B</p><img src='remote'>", "A & B"},
		{"Content-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\nContent-Type: text/plain\r\nContent-Disposition: attachment\r\n\r\nignored\r\n--b\r\nContent-Type: text/plain; charset=gbk\r\nContent-Transfer-Encoding: quoted-printable\r\n\r\n=C4=E3=BA=C3\r\n--b--\r\n", "你好"},
		{"Content-Type: text/plain\r\nContent-Transfer-Encoding: base64\r\n\r\nSGVsbG8=", "Hello"},
	} {
		view, err := decodeMessage([]byte("Subject: =?UTF-8?B?5L2g5aW9?=\r\n" + tc.raw))
		if err != nil || view.Subject != "你好" || view.Text != tc.want {
			t.Fatalf("view=%+v err=%v", view, err)
		}
	}
}

func TestMailboxReadOneMessage(t *testing.T) {
	for _, valid := range []bool{false, true} {
		client, server := net.Pipe()
		reader := newMailboxReader(t.Context(), &mailboxConfig{Folders: []string{"INBOX"}}, nil)
		reader.conn = client
		reader.rd = bufio.NewReader(client)
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer server.Close()
			in := bufio.NewReader(server)
			line, _ := in.ReadString('\n')
			tag, cmd, _ := strings.Cut(strings.TrimSpace(line), " ")
			if cmd != `EXAMINE "INBOX"` {
				t.Errorf("unexpected command %q", cmd)
				return
			}
			fmt.Fprintf(server, "* OK [UIDVALIDITY 12] valid\r\n%s OK done\r\n", tag)
			line, _ = in.ReadString('\n')
			tag, cmd, _ = strings.Cut(strings.TrimSpace(line), " ")
			if !valid {
				if line != "" {
					t.Error("fetched after validity changed")
				}
				return
			}
			if cmd != "UID FETCH 33 (UID BODY.PEEK[]<0.1048576>)" {
				t.Errorf("unexpected command %q", cmd)
				return
			}
			mail := "Subject: notice\r\n\r\nHello"
			fmt.Fprintf(server, "* 7 FETCH (UID 33 BODY[]<0> {%d}\r\n%s)\r\n%s OK done\r\n", len(mail), mail, tag)
		}()
		ref := messageRef{Folder: "INBOX", Validity: "12", UID: 33}
		if !valid {
			ref.Validity = "11"
		}
		view, err := reader.message(ref)
		client.Close()
		<-done
		if valid && (err != nil || view.Text != "Hello" || view.Subject != "notice") {
			t.Fatalf("view=%+v err=%v", view, err)
		}
		if !valid && err == nil {
			t.Fatal("accepted old validity")
		}
	}
}
