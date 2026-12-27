// Code generated from curl-8_24_0 docs/cmdline-opts. See COPYING.curl. DO NOT EDIT.
package curl

import "context"

const (
	schemes                  = "dict file ftp ftps gopher gophers http https imap imaps ipfs ipns ldap ldaps mqtt mqtts pop3 pop3s rtmp rtmpe rtmps rtmpt rtmpte rtmpts rtsp scp sftp smb smbs smtp smtps telnet tftp ws wss"
	ProtocolDICT    Protocol = "dict"
	ProtocolFILE    Protocol = "file"
	ProtocolFTP     Protocol = "ftp"
	ProtocolFTPS    Protocol = "ftps"
	ProtocolGOPHER  Protocol = "gopher"
	ProtocolGOPHERS Protocol = "gophers"
	ProtocolHTTP    Protocol = "http"
	ProtocolHTTPS   Protocol = "https"
	ProtocolIMAP    Protocol = "imap"
	ProtocolIMAPS   Protocol = "imaps"
	ProtocolIPFS    Protocol = "ipfs"
	ProtocolIPNS    Protocol = "ipns"
	ProtocolLDAP    Protocol = "ldap"
	ProtocolLDAPS   Protocol = "ldaps"
	ProtocolMQTT    Protocol = "mqtt"
	ProtocolMQTTS   Protocol = "mqtts"
	ProtocolPOP3    Protocol = "pop3"
	ProtocolPOP3S   Protocol = "pop3s"
	ProtocolRTMP    Protocol = "rtmp"
	ProtocolRTMPE   Protocol = "rtmpe"
	ProtocolRTMPS   Protocol = "rtmps"
	ProtocolRTMPT   Protocol = "rtmpt"
	ProtocolRTMPTE  Protocol = "rtmpte"
	ProtocolRTMPTS  Protocol = "rtmpts"
	ProtocolRTSP    Protocol = "rtsp"
	ProtocolSCP     Protocol = "scp"
	ProtocolSFTP    Protocol = "sftp"
	ProtocolSMB     Protocol = "smb"
	ProtocolSMBS    Protocol = "smbs"
	ProtocolSMTP    Protocol = "smtp"
	ProtocolSMTPS   Protocol = "smtps"
	ProtocolTELNET  Protocol = "telnet"
	ProtocolTFTP    Protocol = "tftp"
	ProtocolWS      Protocol = "ws"
	ProtocolWSS     Protocol = "wss"
)

type DICTRequest Request

func (c *Client) DICT(ctx context.Context, r DICTRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "dict")
}

type FILERequest Request

func (c *Client) FILE(ctx context.Context, r FILERequest) (*Response, error) {
	return c.execute(ctx, Request(r), "file")
}

type FTPRequest Request

func (c *Client) FTP(ctx context.Context, r FTPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ftp ftps")
}

type FTPSRequest Request

func (c *Client) FTPS(ctx context.Context, r FTPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ftps")
}

type GOPHERRequest Request

func (c *Client) GOPHER(ctx context.Context, r GOPHERRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "gopher gophers")
}

type GOPHERSRequest Request

func (c *Client) GOPHERS(ctx context.Context, r GOPHERSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "gophers")
}

type HTTPRequest Request

func (c *Client) HTTP(ctx context.Context, r HTTPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "http https")
}

type HTTPSRequest Request

func (c *Client) HTTPS(ctx context.Context, r HTTPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "https")
}

type IMAPRequest Request

func (c *Client) IMAP(ctx context.Context, r IMAPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "imap imaps")
}

type IMAPSRequest Request

func (c *Client) IMAPS(ctx context.Context, r IMAPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "imaps")
}

type IPFSRequest Request

func (c *Client) IPFS(ctx context.Context, r IPFSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ipfs")
}

type IPNSRequest Request

func (c *Client) IPNS(ctx context.Context, r IPNSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ipns")
}

type LDAPRequest Request

func (c *Client) LDAP(ctx context.Context, r LDAPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ldap ldaps")
}

type LDAPSRequest Request

func (c *Client) LDAPS(ctx context.Context, r LDAPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ldaps")
}

type MQTTRequest Request

func (c *Client) MQTT(ctx context.Context, r MQTTRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "mqtt mqtts")
}

type MQTTSRequest Request

func (c *Client) MQTTS(ctx context.Context, r MQTTSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "mqtts")
}

type POP3Request Request

func (c *Client) POP3(ctx context.Context, r POP3Request) (*Response, error) {
	return c.execute(ctx, Request(r), "pop3 pop3s")
}

type POP3SRequest Request

func (c *Client) POP3S(ctx context.Context, r POP3SRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "pop3s")
}

type RTMPRequest Request

func (c *Client) RTMP(ctx context.Context, r RTMPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmp")
}

type RTMPERequest Request

func (c *Client) RTMPE(ctx context.Context, r RTMPERequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmpe")
}

type RTMPSRequest Request

func (c *Client) RTMPS(ctx context.Context, r RTMPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmps")
}

type RTMPTRequest Request

func (c *Client) RTMPT(ctx context.Context, r RTMPTRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmpt")
}

type RTMPTERequest Request

func (c *Client) RTMPTE(ctx context.Context, r RTMPTERequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmpte")
}

type RTMPTSRequest Request

func (c *Client) RTMPTS(ctx context.Context, r RTMPTSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtmpts")
}

type RTSPRequest Request

func (c *Client) RTSP(ctx context.Context, r RTSPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "rtsp")
}

type SCPRequest Request

func (c *Client) SCP(ctx context.Context, r SCPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "scp")
}

type SFTPRequest Request

func (c *Client) SFTP(ctx context.Context, r SFTPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "sftp")
}

type SMBRequest Request

func (c *Client) SMB(ctx context.Context, r SMBRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "smb smbs")
}

type SMBSRequest Request

func (c *Client) SMBS(ctx context.Context, r SMBSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "smbs")
}

type SMTPRequest Request

func (c *Client) SMTP(ctx context.Context, r SMTPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "smtp smtps")
}

type SMTPSRequest Request

func (c *Client) SMTPS(ctx context.Context, r SMTPSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "smtps")
}

type TELNETRequest Request

func (c *Client) TELNET(ctx context.Context, r TELNETRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "telnet")
}

type TFTPRequest Request

func (c *Client) TFTP(ctx context.Context, r TFTPRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "tftp")
}

type WSRequest Request

func (c *Client) WS(ctx context.Context, r WSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "ws wss")
}

type WSSRequest Request

func (c *Client) WSS(ctx context.Context, r WSSRequest) (*Response, error) {
	return c.execute(ctx, Request(r), "wss")
}
