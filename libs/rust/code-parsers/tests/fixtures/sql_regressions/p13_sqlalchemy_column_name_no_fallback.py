from sqlalchemy import Column, Integer, MetaData, Table, quoted_name
from .ext import CONST, IMPORTED_NAME

P = "tenant"
meta = MetaData()

class BadCols(Base):
    __tablename__ = "bad_cols"
    owner = Column(f"{P}_id", Integer)
    a = Column(IMPORTED_NAME, Integer)
    b = Column(name=CONST, type_=Integer)
    c = Column(quoted_name("X", True), Integer)
    d = Column(
        # leading comment
        "real_d",
        Integer,
    )

core_tbl = Table(
    # leading comment before table name
    "real_t",
    meta,
    Column("id", Integer, primary_key=True),
)
