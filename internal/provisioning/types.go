package provisioning

import "github.com/rychkin/Begom/internal/model"

type Credentials struct {
	Host            string `json:"host"`
	Port            int    `json:"port"`
	User            string `json:"user"`
	Password        string `json:"password,omitempty"`
	PrivateKey      string `json:"private_key,omitempty"`
	Passphrase      string `json:"passphrase,omitempty"`
	SudoPassword    string `json:"sudo_password,omitempty"`
	HostKey         string `json:"host_key"`
	CoordinatorHost string `json:"coordinator_host"`
}
type Request struct {
	Credentials Credentials        `json:"credentials"`
	Worker      model.WorkerConfig `json:"worker"`
	UID         int                `json:"uid"`
}
