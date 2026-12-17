package main

import (
	"fmt"
	"strings"

	"github.com/dolthub/go-mysql-server/sql"
	"github.com/dolthub/go-mysql-server/sql/types"
	thingsdb "github.com/thingsdb/go-thingsdb"
	"github.com/vmihailenco/msgpack/v5"
)

const SchemaVersion = 4

const InfoProcedure = "get_info"
const SchemaProcedure = "get_schema"
const SanityCheckProcedure = "sanity_check"
const EncryptPasswords = "encrypt_passwords"

type ForeignKey struct {
	Table  string `json:"table"`
	Column string `json:"column"`
}

type Schema struct {
	SchemaVersion int     `msgpack:"schema_version"`
	Version       int     `msgpack:"version"`
	Database      string  `msgpack:"database"`
	Users         []User  `msgpack:"users"`
	Tables        []Table `msgpack:"tables"`
}

type User struct {
	Username string `msgpack:"username"`
	Password string `msgpack:"password"`
	Scope    string `msgpack:"scope"`
	Write    bool   `msgpack:"write"`
}

type Column struct {
	Name          string      `msgpack:"name"`
	Type          string      `msgpack:"type"`
	Primary       bool        `msgpack:"primary"`
	Nullable      bool        `msgpack:"nullable"`
	Writable      bool        `msgpack:"writable"`
	AutoIncrement bool        `msgpack:"auto_increment"`
	DefaultExpr   string      `msgpack:"default_expr"`
	Comment       string      `msgpack:"comment"`
	ForeignKey    *ForeignKey `msgpack:"foreign_key"`
}

type Select struct {
	All    string `msgpack:"all"`
	Filter string `msgpack:"filter"`
	Count  string `msgpack:"count"`
}

type Mutate struct {
	Update string `msgpack:"update"`
	Insert string `msgpack:"insert"`
	Delete string `msgpack:"delete"`
}

type Table struct {
	Name    string   `msgpack:"name"`
	Scope   string   `msgpack:"scope"`
	Columns []Column `msgpack:"columns"`
	Select  Select   `msgpack:"select"`
	Mutate  Mutate   `msgpack:"mutate"`
	Comment string   `msgpack:"comment"`
}

func mapColumnType(t string) (sql.Type, error) {
	switch t {
	case "Int64":
		return types.Int64, nil
	case "Int32":
		return types.Int32, nil
	case "Int16":
		return types.Int16, nil
	case "Int8":
		return types.Int8, nil
	case "Uint64":
		return types.Uint64, nil
	case "Uint32":
		return types.Uint32, nil
	case "Uint16":
		return types.Uint16, nil
	case "Uint8":
		return types.Uint8, nil
	case "Float64":
		return types.Float64, nil
	case "Float32":
		return types.Float32, nil
	case "Boolean":
		return types.Boolean, nil
	case "TinyText":
		return types.TinyText, nil
	case "Text":
		return types.Text, nil
	case "LongText":
		return types.LongText, nil
	case "Blob":
		return types.Blob, nil
	case "Datetime":
		return types.Datetime, nil
	case "Timestamp":
		return types.Timestamp, nil
	case "JSON":
		return types.JSON, nil

	default:
		return nil, fmt.Errorf("unsupported column type: %s", t)
	}
}

func setupCollection(schemaScope string) error {
	_, err := conn.QueryRaw(schemaScope, strings.ReplaceAll(`
		try(commit("Setup schema collection for the Mysql Endpoint module"));

		new_type('ForeignKey', HID);
		new_type('Column', HID);
		new_type('Schema', HID);
		new_type('Select', HID);
		new_type('Table', HID);
		new_type('User', HID);
		new_type('Info', HID);

		set_type('Info', {
			config: '&any',
			schema: '&any',
		});

		set_enum('ColumnType', {
			INT64: 'Int64',
			INT32: 'Int32',
			INT16: 'Int16',
			INT8: 'Int8',
			UINT64: 'Uint64',
			UINT32: 'Uint32',
			UINT16: 'Uint16',
			UINT8: 'Uint8',
			FLOAT64: 'Float64',
			FLOAT32: 'Float32',
			BOOLEAN: 'Boolean',
			TINYTEXT: 'TinyText',
			TEXT: 'Text',
			LONGTEXT: 'LongText',
			BLOB: 'Blob',
			DATETIME: 'Datetime',
			TIMESTAMP: 'Timestamp',
			JSON: 'JSON',
		});
		set_type('ForeignKey', {
			table: 'str',
			column: 'str',
		});
		set_type('Column', {
			name: 'str',
			type: 'ColumnType',
			primary: 'bool',
			nullable: 'bool',
			foreign_key: 'ForeignKey?',
			comment: 'str?',
		});
		set_type('Select', {
			all: 'str',
			filter: 'str?',
			count: 'str?',
		});
		set_type('Table', {
			name: 'str',
			scope: 'str?',  // if nil, scope must be defined by user.scope
			columns: '[Column]',
			select: 'Select',
			comment: 'str?',
		});
		set_type('User', {
			username: 'str',
			password: 'str',
			scope: 'str?',  // if set, the table.scope will be ignore
		});
		set_type('Schema', {
			schema_version: 'pint(ro)',
			version: 'pint',
			database: 'str',
			users: '{User}',
			tables: '{Table}',
			ev: 'room',
		});

		.to_type('Schema');

		new_procedure('get_schema', || .wrap(&{
			schema_version: 'pint',
			version: 'pint',
			database: 'str',
			users: [{
				username: 'str',
				password: 'str',
				scope: 'str?',
			}],
			tables: [{
				name: 'str',
				scope: 'str?',
				columns: [{
					name: 'str',
					type: 'any',
					primary: 'bool?',
					nullable: 'bool?',
					unsigned: 'bool?',
					comment: 'str?',
				}],
				select: {
					all: 'str',
					filter: 'str?',
					count: 'str?',
				},
				comment: 'str?',
			}]
		}));

		new_procedure('get_info', |cfg| Info{config: cfg, schema: get_schema()}.wrap());

		new_procedure('sanity_check', |schema_version| {
			assert(
				type(root()) == 'Schema',
				$Invalid collection root: expected type "Schema", but got "{type(root())}"$
			);
			assert(
				.get('schema_version') == schema_version,
				$Unsupported schema_version: expected {schema_version}, but found {.get('schema_version')}$
			);
			nil;
		});

		'DONE';
	`, "$", "`"), nil)
	return err
}

func toSchemaV2(schemaScope string) error {
	_, err := conn.QueryRaw(schemaScope, strings.ReplaceAll(`
		commit("Rename Schema to MySQLSchema and allow raw bytes for encrypted user passwords (requires 'encryption_key').");

		// Rename root type Schema -> MySQLSchema and update sanity_check accordingly
		rename_type('Schema', 'MySQLSchema');
		mod_procedure('sanity_check', |schema_version| {
			'Validate the root type and schema version of the collection.';
			assert(
				type(root()) == 'MySQLSchema',
				$Invalid collection root: expected type "MySQLSchema", but got "{type(root())}"$
			);
			assert(
				.get('schema_version') == schema_version,
				$Unsupported schema_version: expected {schema_version}, but found {.get('schema_version')}$
			);
			nil;
		});

		// Change User.password to 'raw' so both plaintext (str) and encrypted (bytes)
		// passwords are allowed. Configure the key on the module:
		//
		//   set_module_conf('mysqlendpoint', {
		//       encryption_key: 'my-secret-key'
		//   });
		mod_type('User', 'mod', 'password', 'raw');
		mod_procedure('get_schema', |enc_key| {
			'Return the wrapped schema definition, decrypting User passwords if stored as bytes.';
			.wrap(&{
				schema_version: 'pint',
				version: 'pint',
				database: 'str',
				users: [{
					username: 'str',
					password: |this| is_bytes(this.password) ? str(this.password.decrypt(enc_key)) : this.password,
					scope: 'str?',
				}],
				tables: [{
					name: 'str',
					scope: 'str?',
					columns: [{
						name: 'str',
						type: 'any',
						primary: 'bool?',
						nullable: 'bool?',
						unsigned: 'bool?',
						comment: 'str?',
					}],
					select: {
						all: 'str',
						filter: 'str?',
						count: 'str?',
					},
					comment: 'str?',
				}]
			});
		});

		// Encrypt any plaintext User passwords using the configured encryption key.
		// Because most calls find nothing to encrypt, the write is deferred into a
		// future so a ThingsDB change is only created when plaintext passwords exist.
		new_procedure('encrypt_passwords', |enc_key| {
			'Encrypt plaintext User passwords in place using the provided encryption key.';
			users = .users.filter(|u| is_str(u.password));
			if (users && enc_key) {
				future(|enc_key| {
					.users.filter(|u| is_str(u.password)).each(|u| {
						u.password = bytes(u.password).encrypt(enc_key);
					});
				});
			};
		});

		// Update get_info to forward enc_key when loading the schema
		mod_procedure('get_info', |cfg, enc_key| {
			'Return module configuration and wrapped schema. Triggered by module.info().';
			Info{config: cfg, schema: get_schema(enc_key)}.wrap();
		});

		// Bump schema_version to 2
		mod_type('MySQLSchema', 'nro', 'schema_version', || {
			.schema_version = 2;
		});

		'DONE';
	`, "$", "`"), nil)
	return err
}

func toSchemaV3(schemaScope string) error {
	_, err := conn.QueryRaw(schemaScope, strings.ReplaceAll(`
		commit("Allow SQL mutations.");

		// Create hidden Mutate type for optional table write queries
		new_type('Mutate', HID);
		set_type('Mutate', {
			update: 'str?',
			insert: 'str?',
			delete: 'str?',
		});

		// Add mutation config to Table (defaults to Mutate{} with all nil fields),
		// per-column writability to Column (defaults to false),
		// and global write permission to User (defaults to false).
		mod_type('Table', 'add', 'mutate', 'Mutate');
		mod_type('Column', 'add', 'writable', 'bool');
		mod_type('User', 'add', 'write', 'bool');

		// Update get_schema to expose the new fields
		mod_procedure('get_schema', |enc_key| {
			'Return the wrapped schema definition, decrypting User passwords if stored as bytes.';
			.wrap(&{
				schema_version: 'pint',
				version: 'pint',
				database: 'str',
				users: [{
					username: 'str',
					password: |this| is_bytes(this.password)
						? str(this.password.decrypt(enc_key))
						: this.password,
					scope: 'str?',
					write: 'bool',
				}],
				tables: [{
					name: 'str',
					scope: 'str?',
					columns: [{
						name: 'str',
						type: 'any',
						primary: 'bool',
						nullable: 'bool',
						writable: 'bool',
						foreign_key: {
							table: 'str',
							column: 'str',
						},
						comment: 'str?',
					}],
					select: {
						all: 'str',
						filter: 'str?',
						count: 'str?',
					},
					mutate: {
						update: 'str?',
						insert: 'str?',
						delete: 'str?',
					},
					comment: 'str?',
				}],
			});
		});

		// Bump schema_version from 2 to 3
		mod_type('MySQLSchema', 'nro', 'schema_version', || {
			.schema_version = 3;
		});

		'DONE';
	`, "$", "`"), nil)
	return err
}

func toSchemaV4(schemaScope string) error {
	_, err := conn.QueryRaw(schemaScope, strings.ReplaceAll(`
		commit("Add default_expr value and auto-increment to Column type.");

		// Add default_expr and auto-increment
		mod_type('Column', 'add', 'default_expr', 'str?');
		mod_type('Column', 'add', 'auto_increment', 'bool');

		// Update get_schema to expose the new fields
		mod_procedure('get_schema', |enc_key| {
			'Return the wrapped schema definition, decrypting User passwords if stored as bytes.';
			.wrap(&{
				schema_version: 'pint',
				version: 'pint',
				database: 'str',
				users: [{
					username: 'str',
					password: |this| is_bytes(this.password)
						? str(this.password.decrypt(enc_key))
						: this.password,
					scope: 'str?',
					write: 'bool',
				}],
				tables: [{
					name: 'str',
					scope: 'str?',
					columns: [{
						name: 'str',
						type: 'enum',
						primary: 'bool',
						nullable: 'bool',
						writable: 'bool',
						auto_increment: 'bool',
						default_expr: 'str?',
						foreign_key: {
							table: 'str',
							column: 'str',
						},
						comment: 'str?',
					}],
					select: {
						all: 'str',
						filter: 'str?',
						count: 'str?',
					},
					mutate: {
						update: 'str?',
						insert: 'str?',
						delete: 'str?',
					},
					comment: 'str?',
				}],
			});
		});

		// Bump schema_version from 3 to 4
		mod_type('MySQLSchema', 'nro', 'schema_version', || {
			.schema_version = 4;
		});

		'DONE';
	`, "$", "`"), nil)
	return err
}

func ensureCollection(schemaScope string) error {
	if conn == nil {
		return fmt.Errorf("no thingsdb connection")
	}

	collectionName, err := thingsdb.CnScope(schemaScope)

	if err != nil {
		return err
	}

	vars := map[string]any{
		"name":  collectionName,
		"scope": schemaScope,
	}

	var hasCollection bool
	res, err := conn.QueryRaw("/t", `
		has_collection(name);
	`, vars)
	if err != nil {
		return err
	}
	if err := msgpack.Unmarshal(res, &hasCollection); err != nil {
		return err
	}

	if !hasCollection {
		_, err := conn.QueryRaw("/t", `
			try(commit("Add schema collection for the Mysql Endpoint module"));
			new_collection(name);
		`, vars)
		if err != nil {
			return err
		}
		if err := setupCollection(schemaScope); err != nil {
			return err
		}
	}

	var currentSchemaVersion int64
	err = conn.QueryInto(schemaScope, ".schema_version;", nil, &currentSchemaVersion)
	if err != nil {
		return err
	}

	if currentSchemaVersion == 1 {
		_, err := conn.QueryRaw("/t", `
			try(commit("Enable history for MySQL Scema scope"));
			set_history(scope, true);
		`, vars)
		if err != nil {
			return err
		}
		if err := toSchemaV2(schemaScope); err != nil {
			return err
		}
		currentSchemaVersion = 2
	}

	if currentSchemaVersion == 2 {
		if err := toSchemaV3(schemaScope); err != nil {
			return err
		}
		currentSchemaVersion = 3
	}

	if currentSchemaVersion == 3 {
		if err := toSchemaV4(schemaScope); err != nil {
			return err
		}
	}

	_, err = conn.RunRaw(schemaScope, SanityCheckProcedure, []any{SchemaVersion})
	return err
}
